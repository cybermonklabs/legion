import type { CommentDelivery, DisplayTree } from "@legion/contracts";
import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { Button } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useState } from "react";
import { api } from "../../api/client";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick, heldPress } from "../../components/held-press";
import { RETRYING } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts, type AgentText } from "../refs/AgentName";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownRendering,
  renderWithEngine,
} from "../refs/markdown-engine";
import type { PostDeletion } from "../refs/post-marks";
import { nodeRouteFromHref } from "../refs/routes";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { latestAttempts } from "./conversation-model";
import { DeliveryRecipient } from "./DeliveryRecipient";
import {
  type CommentDeliveryAttempt,
  capabilitiesForTarget,
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  keptForRole,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  targetPart,
  withdrawnText,
  withGuidance,
} from "./delivery";
import { ResendModes, takesMode } from "./TargetedMessageCard";
import { useTabAgents } from "./tab-values";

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
  hasPost,
  onRetry,
  sending,
}: {
  comment: MentionedPost;
  deleted: PostDeletion | null;
  deliveries: readonly CommentDeliveryAttempt[];
  fit?: "whole" | "line";
  hasPost: (delivery: CommentDeliveryAttempt) => boolean;
  onRetry: MentionRetryPress;
  sending: CommentDeliveryAttempt | undefined;
}): ReactNode {
  const agents = useTabAgents();
  const retrying = sending !== undefined;
  const [mentionTitles, setMentionTitles] = useState<ReadonlyMap<string, string>>();
  useLayoutEffect(
    () =>
      renderWithEngine(comment.body, comment.body_tree, "space", "text", ({ parsed, pending }) => {
        setMentionTitles(pending ? undefined : storedMentionTitles(parsed));
      }),
    [comment.body, comment.body_tree]
  );
  const offered = resendable(deleted);
  const latest = latestAttempts(deliveries);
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
        const actionable =
          offered && latest.get(delivery.target) === delivery.attempt && !hasPost(delivery);
        const canRetry = takesMode(capabilities, delivery.delivery);
        const sendingMode =
          sending !== undefined && attemptKey(sending) === attemptKey(delivery)
            ? sending.delivery
            : undefined;
        const retryWords = sendingMode === delivery.delivery ? RETRYING : "Retry";
        const guidance = actionable && !line ? failureGuidance(delivery) : undefined;
        const recipient = targetPart(delivery.target, mentionTitles);
        const ended = delivery.state === "failed" && delivery.error === DELETED_POST_DELIVERY_ERROR;
        const withdrawn = delivery.withdrawn_at != null;
        const retries = canRetry && actionable && (delivery.state === "failed" || withdrawn);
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
              {withdrawn ? (
                withdrawnText
              ) : delivery.state === "queued" ? (
                <AgentParts
                  parts={queuedAttemptParts(
                    recipient,
                    keptForRole(delivery.target, delivery.session_id)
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
            {!retries ? null : line ? (
              <>
                {" "}
                <Button
                  onClick={heldPress(retrying, () => onRetry(delivery, recipient)).onClick}
                  pending={retrying}
                  presentation="retry"
                  variant="inline"
                >
                  {retryWords}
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
                  {retryWords}
                </Button>
              </div>
            )}
            {!actionable || line ? null : (
              <ResendModes
                capabilities={capabilities}
                onRetry={(mode) => onRetry({ ...delivery, delivery: mode }, recipient)}
                retrying={retrying}
                sending={sendingMode}
                state={delivery.state}
                targetName={recipient}
                used={delivery.delivery}
                variant="link"
                withdrawn={withdrawn}
              />
            )}
            {canRetry || (actionable && delivery.state === "sent" && !withdrawn) ? null : (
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

function attemptKey({ attempt, comment_id, target }: CommentDeliveryAttempt): string {
  return `${comment_id} ${target} ${attempt}`;
}

interface RetryPress {
  readonly delivery: CommentDeliveryAttempt;
  readonly recipient: AgentPart;
}

export interface MentionRetry {
  readonly press: MentionRetryPress;
  readonly sending: CommentDeliveryAttempt | undefined;
}

export function useMentionRetry(
  text: Pick<AgentText, "part">,
  onAnswer: (answer: CommentDelivery | null, press: WritePress) => unknown
): MentionRetry {
  const guard = useSubmitGuard();
  const retry = useKeyedWrite<CommentDelivery, RetryPress, WritePress>({
    label: ({ delivery, recipient }) =>
      `Delivery of the comment to ${text.part(recipient)} again, as ${MODE_LABELS[delivery.delivery]}`,
    onMutate: pressOfWrite,
    onSettled: () => guard.release(),
    onSuccess: (answer, _retry, press) => onAnswer(answer, press),
    method: "POST",
    write: ({ delivery }, bounds) =>
      api.createCommentDelivery(delivery.comment_id, delivery.target, delivery.delivery, bounds),
  });
  return {
    press: (delivery, recipient) => guard.guard(() => retry.mutate({ delivery, recipient })),
    sending: retry.isPending ? retry.variables?.delivery : undefined,
  };
}
