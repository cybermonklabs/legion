import {
  DELETED_POST_DELIVERY_ERROR,
  sendNeverTried,
} from "@legion/contracts/dispatch-api-constants";
import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { Button } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useState } from "react";
import { api } from "../../api/client";
import type { CommentDelivery, DisplayTree } from "../../api/types";
import { armHeldClick, heldPress } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts, type AgentText } from "../refs/AgentName";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownRendering,
  renderWithEngine,
} from "../refs/markdown-engine";
import { sessionOfAddress } from "../refs/party-mention";
import type { PostDeletion } from "../refs/post-marks";
import { nodeRouteFromHref } from "../refs/routes";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { DeliveryRecipient } from "./DeliveryRecipient";
import {
  type CommentDeliveryAttempt,
  capabilitiesForTarget,
  deferredForRole,
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  isSafeRetry,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  takenLater,
  withGuidance,
} from "./delivery";
import { useTabAgents } from "./tab-values";

export function targetPart(
  target: string | null,
  storedTitles?: ReadonlyMap<string, string>
): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined
    ? target
    : { sessionId, storedTitle: storedTitles?.get(sessionId) };
}

function storedMentionTitles(
  parsed: MarkdownRendering["parsed"]
): ReadonlyMap<string, string> | undefined {
  if (parsed === undefined) return undefined;
  const titles = new Map<string, string>();
  let readTo = 0;
  parsed.descendants((node, position, parent, index) => {
    if (position < readTo || node.type.spec.code === true) return false;
    const link = linkMarkOf(node);
    const href = link?.attrs.href;
    if (link === undefined || typeof href !== "string" || parent === null) return;
    const written = linkWordsAt(parent, index, link);
    readTo = position + written.words.length;
    const route = nodeRouteFromHref(href);
    if (route?.kind !== "agent-session" || !isMentionWords(written.words, written.formatting))
      return;
    const title = written.words.slice(MENTION_SIGN.length).trim();
    if (title !== "" && !titles.has(route.session)) titles.set(route.session, title);
  });
  return titles.size === 0 ? undefined : titles;
}

export interface MentionedPost {
  readonly body: string;
  readonly body_tree?: DisplayTree | undefined;
}

export type MentionRetryPress = (delivery: CommentDeliveryAttempt, recipient: AgentPart) => void;

export function CommentDeliveryList({
  comment,
  deleted,
  deliveries,
  fit = "whole",
  onRetry,
  retrying,
}: {
  comment: MentionedPost;
  deleted: PostDeletion | null;
  deliveries: readonly CommentDeliveryAttempt[];
  fit?: "whole" | "line";
  onRetry: MentionRetryPress;
  retrying: boolean;
}): ReactNode {
  const agents = useTabAgents();
  const [mentionTitles, setMentionTitles] = useState<ReadonlyMap<string, string>>();
  useLayoutEffect(
    () =>
      renderWithEngine(comment.body, comment.body_tree, "space", "text", ({ parsed, pending }) => {
        setMentionTitles(pending ? undefined : storedMentionTitles(parsed));
      }),
    [comment.body, comment.body_tree]
  );
  const offered = resendable(deleted);
  const line = fit === "line";
  return (
    <ul
      aria-label="Mention deliveries"
      className={
        line
          ? "col-span-full min-w-0 py-1 text-xs text-page-muted [overflow-wrap:anywhere]"
          : `mt-2 space-y-1 text-xs [overflow-wrap:anywhere] ${textSecondaryOnSurface}`
      }
    >
      {deliveries.map((delivery) => {
        const capabilities = capabilitiesForTarget(delivery.target, agents);
        const outcome = {
          state: delivery.state,
          createdAt: delivery.created_at,
          duplicate: delivery.duplicate,
          answeredWithError: delivery.answeredWithError,
          error: delivery.error,
          neverTried: sendNeverTried(delivery),
          takenLater: takenLater(delivery, deliveries),
        };
        const safeRetry = offered && isSafeRetry(outcome);
        const canRetry = capabilities === undefined || capabilities.includes(delivery.delivery);
        const guidance = offered && !line ? failureGuidance(outcome, "mention") : undefined;
        const recipient = targetPart(delivery.target, mentionTitles);
        const ended = delivery.state === "failed" && delivery.error === DELETED_POST_DELIVERY_ERROR;
        const failure =
          delivery.error === null || ended
            ? undefined
            : line
              ? delivery.error
              : failedSendWords(delivery.error, delivery);
        return (
          <li
            className={line ? undefined : "flex flex-wrap items-center gap-x-2"}
            key={`${delivery.target}:${delivery.attempt}`}
          >
            <span>
              <DeliveryRecipient reached={delivery.session_id} recipient={recipient} /> ·{" "}
              {delivery.state === "queued" ? (
                <AgentParts
                  parts={queuedAttemptParts(
                    recipient,
                    deferredForRole(delivery.target, delivery.session_id),
                    delivery.deferred_by
                  )}
                />
              ) : delivery.duplicate === true ? (
                duplicateText
              ) : ended ? (
                endedByDeleteText
              ) : (
                delivery.state
              )}
              {failure === undefined
                ? ""
                : ` · ${guidance === undefined ? failure : withGuidance(failure, guidance)}`}
              {delivery.error === null && guidance !== undefined ? ` · ${guidance}` : ""}
            </span>
            {!canRetry || !safeRetry ? null : line ? (
              <>
                {" "}
                <Button
                  onClick={heldPress(retrying, () => onRetry(delivery, recipient)).onClick}
                  pending={retrying}
                  presentation="retry"
                  surface="page"
                  variant="inline"
                >
                  {retrying ? "Retrying…" : "Retry"}
                </Button>
              </>
            ) : (
              <div className="flex min-h-8 any-pointer-coarse:min-h-11">
                <Button
                  onClick={(event) => {
                    armHeldClick(event);
                    onRetry(delivery, recipient);
                  }}
                  pending={retrying}
                  variant="link"
                  wrap
                >
                  {retrying ? "Retrying…" : "Retry"}
                </Button>
              </div>
            )}
            {canRetry ? null : (
              <>
                {line ? " " : null}
                <span className={line ? undefined : textMutedOnSurface}>
                  <AgentParts
                    parts={[recipient, ` no longer supports ${MODE_LABELS[delivery.delivery]}.`]}
                  />
                </span>
              </>
            )}
          </li>
        );
      })}
    </ul>
  );
}

interface RetryPress {
  readonly delivery: CommentDeliveryAttempt;
  readonly recipient: AgentPart;
}

export interface MentionRetry {
  readonly press: MentionRetryPress;
  readonly retrying: boolean;
}

export function useMentionRetry(
  text: Pick<AgentText, "part">,
  onAnswer: (answer: CommentDelivery | null) => void
): MentionRetry {
  const guard = useSubmitGuard();
  const retry = useKeyedWrite<CommentDelivery, RetryPress>({
    label: ({ delivery, recipient }) =>
      `Delivery of the comment to ${text.part(recipient)} again, as ${MODE_LABELS[delivery.delivery]}`,
    onSettled: () => guard.release(),
    onSuccess: (answer) => onAnswer(answer),
    method: "POST",
    write: ({ delivery }, bounds) =>
      api.createCommentDelivery(delivery.comment_id, delivery.target, delivery.delivery, bounds),
  });
  return {
    press: (delivery, recipient) => guard.guard(() => retry.mutate({ delivery, recipient })),
    retrying: retry.isPending,
  };
}
