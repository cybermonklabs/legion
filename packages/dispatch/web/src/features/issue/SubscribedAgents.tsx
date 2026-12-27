import { type ReactNode, useState } from "react";

import type { Subscriber } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageLabelChip } from "../../theme/classes";
import {
  pageMutedText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionChipClassName, sessionRemoveButtonClassName } from "../refs/SessionChip";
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
const PAGE_SESSION_REMOVE = `font-medium ${pageMutedText} hover:text-page-failed refused:cursor-not-allowed refused:opacity-50 disabled:cursor-not-allowed disabled:opacity-50`;

export function subscriberProperty(sessionId: string): string {
  return `subscriber:${sessionId}`;
}

function requestedFirst(subscribers: readonly Subscriber[]): readonly Subscriber[] {
  const requested = subscribers.filter((one) => one.unsubscribe_requested === true);
  return [...requested, ...subscribers.filter((one) => one.unsubscribe_requested !== true)];
}

export interface SubscribedAgentsProps {
  drawn?: number;
  onUnsubscribe: (sessionId: string) => void;
  ownerLabel: string;
  subscribers: readonly Subscriber[];
  unsubscribing?: string | undefined;
}

export function SubscribedAgents({
  drawn,
  onUnsubscribe,
  ownerLabel,
  subscribers,
  unsubscribing,
}: SubscribedAgentsProps): ReactNode {
  const [confirming, setConfirming] = useState<Subscriber | undefined>(undefined);
  const text = useAgentText(confirming?.session_id, subscribers.length === 0);
  const tooltips = useTooltips();
  const page = usePageWords();
  const confirmingLabel =
    confirming === undefined ? "" : text.sessionShown(confirming.session_id, confirming.title);

  if (subscribers.length === 0) {
    return null;
  }
  const shown = requestedFirst(subscribers).slice(0, drawn);

  return (
    <section aria-label="Subscribed agents" className="mt-2">
      <h2
        className={`text-sm font-semibold ${page === null ? textSecondaryOnSurface : pageMutedText}`}
      >
        Subscribed agents
      </h2>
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
            <Timestamp at={new Date(subscriber.last_seen).toISOString()} />
            {subscriber.removable ? null : page === null ? (
              <span className="text-xs italic">via {subscriber.via}</span>
            ) : (
              <span className="text-xs italic" {...page.pageChrome}>
                {UNSUBSCRIBE_WIDER}
              </span>
            )}
            {subscriber.unsubscribe_requested === true ? (
              <span className="text-xs italic" {...page?.pageChrome}>
                {UNSUBSCRIBE_REQUESTED}
              </span>
            ) : (
              <button
                className={page === null ? sessionRemoveButtonClassName : PAGE_SESSION_REMOVE}
                disabled={!subscriber.removable}
                {...heldPress(unsubscribing === subscriber.session_id, () =>
                  setConfirming(subscriber)
                )}
                title={
                  subscriber.removable || !tooltips
                    ? undefined
                    : unsubscribeWiderTooltip(subscriber.via)
                }
                type="button"
              >
                {unsubscribing === subscriber.session_id ? UNSUBSCRIBE_SENDING : UNSUBSCRIBE}
              </button>
            )}
          </li>
        ))}
      </ul>
      {subscribers.some((subscriber) => subscriber.unsubscribe_requested === true) ? (
        <p
          className={`mt-2 text-xs ${page === null ? textMutedOnSurface : pageMutedText}`}
          {...page?.pageChrome}
        >
          {UNSUBSCRIBE_REQUESTED_NOTE}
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
