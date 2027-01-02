import type { Subscriber } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type ReactNode, useId, useState } from "react";

import { armHeldClick, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PagePalette, usePageWords, useTooltips } from "../../components/tooltips";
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
  const widerId = useId();
  const confirmingLabel =
    confirming === undefined ? "" : text.sessionShown(confirming.session_id, confirming.title);

  if (subscribers.length === 0) {
    return null;
  }
  const shown = requestedFirst(subscribers).slice(0, drawn);
  const widerReason = ({ session_id, via }: Subscriber) => {
    const words = unsubscribeWiderTooltip(via);
    return page === null ? words : { id: `${widerId}-${session_id}`, words };
  };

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
              <PagePalette>
                <Button
                  onClick={(event) => {
                    armHeldClick(event);
                    setConfirming(subscriber);
                  }}
                  pending={unsubscribing !== undefined}
                  variant="link-danger"
                  {...refusedFor(subscriber.removable ? undefined : widerReason(subscriber))}
                >
                  {unsubscribing === subscriber.session_id ? UNSUBSCRIBE_SENDING : UNSUBSCRIBE}
                </Button>
              </PagePalette>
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
