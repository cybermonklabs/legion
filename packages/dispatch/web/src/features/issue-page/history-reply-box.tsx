import type { Comment } from "@legion/contracts";
import {
  type MutationKey,
  type QueryClient,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef } from "react";

import { issueCommentsQuery } from "../../api/queries";
import { usePageIssueQuery } from "../../hooks/usePageIssueQuery";
import { agentThreadOf, type ReplyTarget } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { MentionComposer } from "../conversation/MentionComposer";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import type { HistoryTurn } from "./history-model";

export interface HistoryReplyOpen {
  readonly focus: boolean;
  readonly turn: string;
}

const leftOpen = new WeakMap<
  QueryClient,
  Map<string, HistoryReplyOpen & { readonly issueKey: string }>
>();

function replyKey(issueKey: string, root: string): MutationKey {
  return ["history-reply", issueKey, root];
}

export function reopenedReply(
  client: QueryClient,
  issueKey: string,
  root: string
): HistoryReplyOpen | null {
  const name = composerNameOf(replyKey(issueKey, root));
  const open = leftOpen.get(client)?.get(name);
  return open === undefined || unsentDraftsOf(client).read(name) === undefined ? null : open;
}

export function holdsReplyLeftOpen(client: QueryClient, issueKey: string): boolean {
  const unsent = unsentDraftsOf(client);
  return [...(leftOpen.get(client) ?? [])].some(
    ([name, open]) => open.issueKey === issueKey && unsent.read(name) !== undefined
  );
}

function threadOf(comments: readonly Comment[], id: string): ReplyTarget["thread"] {
  const comment = comments.find((one) => one.id === id);
  if (comment === undefined || comment.ask_id !== null) return undefined;
  const head = comments.find((one) => one.id === (comment.reply_to ?? comment.id));
  if (head === undefined) return undefined;
  return agentThreadOf(head, [head, ...comments.filter((one) => one.reply_to === head.id)]);
}

function createdId(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null || !("id" in answer)) return undefined;
  return typeof answer.id === "string" ? answer.id : undefined;
}

export function HistoryReplyBox({
  focus,
  issueKey,
  onClose,
  onSent,
  root,
  turn,
}: {
  readonly focus: boolean;
  readonly issueKey: string;
  readonly onClose: (byReader: boolean) => void;
  readonly onSent: (reply: string | undefined) => void;
  readonly root: HistoryTurn;
  readonly turn: string;
}): ReactNode {
  const client = useQueryClient();
  const place = useRef<HTMLDivElement>(null);
  const held = useRef(focus);
  const closing = useRef(false);
  const closed = useQuery({ ...usePageIssueQuery(issueKey), enabled: false }).data?.closed_at;
  const comments = useQuery({
    ...issueCommentsQuery(issueKey),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
  const parent = comments?.find((one) => one.id === root.id);
  const thread = comments === undefined ? undefined : threadOf(comments, root.id);
  const mutationKey = replyKey(issueKey, root.id);
  useLayoutEffect(() => {
    const box = place.current;
    if (box === null) return;
    const name = composerNameOf(replyKey(issueKey, root.id));
    const acts = (event: Event) => {
      const dialog =
        event.target instanceof Element ? event.target.closest('[role="dialog"], dialog') : null;
      if (dialog !== null && !dialog.contains(box)) return;
      held.current = box.contains(document.activeElement);
    };
    document.addEventListener("pointerdown", acts, true);
    document.addEventListener("keydown", acts, true);
    return () => {
      document.removeEventListener("pointerdown", acts, true);
      document.removeEventListener("keydown", acts, true);
      let left = leftOpen.get(client);
      if (left === undefined) {
        left = new Map();
        leftOpen.set(client, left);
      }
      if (closing.current) left.delete(name);
      else {
        left.set(name, {
          focus: held.current || box.contains(document.activeElement),
          issueKey,
          turn,
        });
      }
    };
  }, [client, issueKey, root.id, turn]);
  return (
    <div className="mt-1 ml-3" data-history-reply-box={root.id} ref={place}>
      <MentionComposer
        autoFocus={focus}
        box="inbox-thread-reply"
        closed={closed !== undefined && closed !== null}
        focusOnReply={focus}
        inline
        kind="comment"
        mutationKey={mutationKey}
        onCancelReply={() => {
          closing.current = true;
          onClose(true);
        }}
        onClose={(byReader) => {
          closing.current = true;
          onClose(byReader);
        }}
        onSent={(answer) => {
          closing.current = true;
          onSent(createdId(answer));
        }}
        owner={{ issueKey, kind: "issue" }}
        readPending={parent === undefined}
        replyParent={parent}
        replyTo={{
          actor: root.author,
          excerpt: "",
          id: root.id,
          parentKind: root.kind,
          questionDocument: root.questionDocument,
          ...(thread === undefined ? {} : { thread }),
        }}
      />
    </div>
  );
}
