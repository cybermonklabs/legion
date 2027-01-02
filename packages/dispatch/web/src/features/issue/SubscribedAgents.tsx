import type { Subscriber } from "@legion/contracts";
import { AGENT_MAY_BE_MISSING, WholeListUnread } from "@legion/contracts/whole-list";
import { type ReactNode, useId, useState } from "react";
import { isEnvoyUnavailable } from "../../api/client";
import { Timestamp } from "../../components/list/age";
import { RefusableButton } from "../../components/RefusableButton";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageLabelChip } from "../../theme/classes";
import {
  pageMutedText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionChipClassName } from "../refs/SessionChip";
import { UnsubscribeDialog } from "./UnsubscribeDialog";
import {
  UNSUBSCRIBE,
  UNSUBSCRIBE_REQUESTED,
  UNSUBSCRIBE_REQUESTED_NOTE,
  UNSUBSCRIBE_SENDING,
  UNSUBSCRIBE_WIDER,
  unsubscribeQuestion,
  unsubscribeWiderTooltip,
} from "./unsubscribe-words";

const PAGE_SESSION_CHIP = `flex items-center gap-2 rounded-full px-3 py-1 text-sm ${pageLabelChip}`;

export function subscriberProperty(sessionId: string): string {
  return `subscriber:${sessionId}`;
}

export function requestedFirst(subscribers: readonly Subscriber[]): Subscriber[] {
  const requested = subscribers.filter((one) => one.unsubscribe_requested === true);
  return [...requested, ...subscribers.filter((one) => one.unsubscribe_requested !== true)];
}

export function subscribersUnread(error: unknown): string {
  if (isEnvoyUnavailable(error)) return "Subscribed agents unavailable — Envoy did not answer.";
  return error instanceof WholeListUnread ? error.message : "Could not load the subscribed agents.";
}

export interface SubscribedAgentsProps {
  drawn?: number;
  incomplete?: boolean | undefined;
  more?: ReactNode;
  onUnsubscribe: (sessionId: string) => void;
  ownerLabel: string;
  subscribers: readonly Subscriber[];
  unsubscribing?: string | undefined;
}

export function SubscribedAgents({
  drawn,
  incomplete,
  more,
  onUnsubscribe,
  ownerLabel,
  subscribers,
  unsubscribing,
}: SubscribedAgentsProps): ReactNode {
  const [confirming, setConfirming] = useState<Subscriber | undefined>(undefined);
  const text = useAgentText(confirming?.session_id, subscribers.length === 0);
  const tooltips = useTooltips();
  const page = usePageWords();
  const widerId = useId();
  const confirmingLabel =
    confirming === undefined ? "" : text.sessionShown(confirming.session_id, confirming.title);

  if (subscribers.length === 0 && incomplete !== true) {
    return null;
  }
  const shown = requestedFirst(subscribers).slice(0, drawn);
  const noteClassName = `mt-2 text-xs ${page === null ? textMutedOnSurface : pageMutedText}`;

  return (
    <section aria-label="Subscribed agents" className="mt-2">
      <h2
        className={`text-sm font-semibold ${page === null ? textSecondaryOnSurface : pageMutedText}`}
      >
        Subscribed agents
      </h2>
      {shown.length === 0 ? null : (
        <ul className="mt-2 flex flex-wrap gap-2">
          {shown.map((subscriber) => (
            <li
              className={page === null ? sessionChipClassName : PAGE_SESSION_CHIP}
              data-details-property={subscriberProperty(subscriber.session_id)}
              key={subscriber.session_id}
            >
              <span title={tooltips ? subscriber.session_id : undefined}>
                <AgentName sessionId={subscriber.session_id} storedTitle={subscriber.title} />
              </span>
              {subscriber.last_seen > 0 ? (
                <Timestamp at={new Date(subscriber.last_seen).toISOString()} />
              ) : null}
              {subscriber.removable ? null : page === null ? (
                <span className="text-xs italic">via {subscriber.via}</span>
              ) : (
                <span
                  className="text-xs italic"
                  id={`${widerId}-${subscriber.session_id}`}
                  {...page.pageChrome}
                >
                  {UNSUBSCRIBE_WIDER}
                </span>
              )}
              {subscriber.unsubscribe_requested === true ? (
                <span className="text-xs italic" {...page?.pageChrome}>
                  {UNSUBSCRIBE_REQUESTED}
                </span>
              ) : (
                <RefusableButton
                  held={unsubscribing !== undefined}
                  look="chip-remove"
                  onPress={() => setConfirming(subscriber)}
                  refusal={subscriber.removable ? null : unsubscribeWiderTooltip(subscriber.via)}
                  refusalShownBy={page === null ? undefined : `${widerId}-${subscriber.session_id}`}
                  tabIndex={subscriber.removable ? undefined : -1}
                >
                  {unsubscribing === subscriber.session_id ? UNSUBSCRIBE_SENDING : UNSUBSCRIBE}
                </RefusableButton>
              )}
            </li>
          ))}
        </ul>
      )}
      {subscribers.some((subscriber) => subscriber.unsubscribe_requested === true) ? (
        <p className={noteClassName} {...page?.pageChrome}>
          {UNSUBSCRIBE_REQUESTED_NOTE}
        </p>
      ) : null}
      {more}
      {incomplete === true ? (
        <p className={noteClassName} {...page?.pageChrome}>
          {AGENT_MAY_BE_MISSING}
        </p>
      ) : null}
      {confirming === undefined ? null : (
        <UnsubscribeDialog
          message={unsubscribeQuestion(confirmingLabel, ownerLabel)}
          onCancel={() => setConfirming(undefined)}
          onConfirm={() => {
            onUnsubscribe(confirming.session_id);
            setConfirming(undefined);
          }}
        />
      )}
    </section>
  );
}
