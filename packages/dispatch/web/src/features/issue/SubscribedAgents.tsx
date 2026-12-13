import { Button } from "@legion/design/components/Button";
import { Row, RowBody, RowGrid, RowMetadata, RowState } from "@legion/design/components/Row";
import { useTooltips } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import { type ReactNode, useRef, useState } from "react";
import type { Subscriber } from "../../api/types";
import { usePageWords } from "../../components/tooltips";
import { AgentName, useAgentText } from "../refs/AgentName";
import { sessionChipClassName, sessionRemoveButtonClassName } from "../refs/SessionChip";
import { Timestamp } from "../refs/Timestamp";
import { UnsubscribeDialog } from "./UnsubscribeDialog";

export interface SubscribedAgentsProps {
  onUnsubscribe: (sessionId: string) => void;
  /** The issue key, or `<project>/<slug>` for a project document — named in the confirm
   * dialog's message and nowhere else, so callers pass a precomputed string rather than an
   * issue/document union this component would have to branch on. */
  ownerLabel: string;
  subscribers: readonly Subscriber[];
}

export function subscriptionExplanation(via: string | undefined): string {
  return `Subscribed only via ${via}, which also covers other issues and documents — cannot unsubscribe just this one`;
}

/** Owner-level facts stay outside the subscription list so its controls and keeper rows do not change. */
export function SubscriberFacts({
  subscribers,
}: Pick<SubscribedAgentsProps, "subscribers">): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  if (tooltips || subscribers.length === 0) return null;
  return (
    <RowBody className="space-y-2">
      {subscribers.map((subscriber) => (
        <dl
          className="min-w-0 space-y-1 type-body"
          data-subscriber-facts={subscriber.session_id}
          key={subscriber.session_id}
        >
          <div>
            <dt className="text-text-muted" {...page?.pageChrome}>
              {page?.PROPERTY_LABELS.session_id ?? "Session ID"}
            </dt>
            <dd
              className="min-w-0 max-w-full font-mono [overflow-wrap:anywhere]"
              {...page?.authorText}
            >
              {subscriber.session_id}
            </dd>
          </div>
          {subscriber.removable || subscriber.via === undefined ? null : (
            <div>
              <dt className="text-text-muted" {...page?.pageChrome}>
                {page?.PROPERTY_LABELS.subscription ?? "Unsubscribe"}
              </dt>
              <dd className="min-w-0 max-w-full [overflow-wrap:anywhere]" {...page?.authorText}>
                {subscriptionExplanation(subscriber.via)}
              </dd>
            </div>
          )}
        </dl>
      ))}
    </RowBody>
  );
}

/**
 * The "Subscribed agents" header section shared by an issue's header and a project
 * document's page: sessions whose persisted Envoy interests include this owner's topic
 * family, one row each, with the session drawn by `AgentName` (its name, its state from the
 * agent registry - running, unresponsive or not running - and a link to its live conversation)
 * and how long ago it was last seen in the row's `who` and `time` places, a subscription wider
 * than this owner in its status place, and an Unsubscribe control that confirms before telling
 * the session it was removed. That state is the registry's alone: the subscribers endpoint's
 * `live` (`Subscriber.live`) is a second snapshot taken at another time, and it knows only two
 * states where the registry knows three, so it is deliberately ignored and one agent never
 * shows two states on one page.
 *
 * Inside `NoTooltips` (`components/tooltips.tsx`, the new issue page) the session's own id is no
 * tooltip, and a subscription wider than this owner says so in the page's words in place of
 * "via" and its topic, because a disabled Unsubscribe raises no tooltip that could say why.
 * Elsewhere a session's id is its name link's tooltip, and the reason a disabled Unsubscribe
 * gives is the tooltip of a named group around it, which takes the focus the disabled button
 * cannot and which no press activates.
 *
 * Each row's session id keys its Details keeper item (`data-details-property`); see the module
 * doc of `packages/design/src/components/focus-place.ts`.
 * Inside `NoTooltips` Unsubscribe stays directly in its list item so Details can find and hand off
 * the controls in row order.
 */
export function SubscribedAgents({
  onUnsubscribe,
  ownerLabel,
  subscribers,
}: SubscribedAgentsProps): ReactNode {
  const [confirming, setConfirming] = useState<Subscriber | undefined>(undefined);
  const nameLinks = useRef(new Map<string, { current: HTMLElement | null }>());
  const nameLink = (sessionId: string) => {
    let link = nameLinks.current.get(sessionId);
    if (link === undefined) {
      link = { current: null };
      nameLinks.current.set(sessionId, link);
    }
    return link;
  };
  const text = useAgentText();
  const tooltips = useTooltips();
  const page = usePageWords();
  // The question names the session as its chip above draws it on this surface.
  const confirmingLabel =
    confirming === undefined ? "" : text.sessionShown(confirming.session_id, confirming.title);

  if (subscribers.length === 0) {
    return null;
  }

  return (
    <section aria-label="Subscribed agents" className="mt-2">
      <h2 className="type-body font-semibold text-text-muted">Subscribed agents</h2>
      <ul className="mt-2 flex flex-col gap-2">
        {subscribers.map((subscriber) => {
          const unsubscribe = (
            <Button
              variant="ghost"
              className={sessionRemoveButtonClassName}
              disabled={!subscriber.removable}
              onClick={() => setConfirming(subscriber)}
              type="button"
            >
              Unsubscribe
            </Button>
          );
          return (
            <li
              className={sessionChipClassName}
              data-details-property={`subscriber:${subscriber.session_id}`}
              key={subscriber.session_id}
            >
              <Row className="min-w-0 flex-1">
                <RowGrid>
                  <RowMetadata>
                    <Tooltip
                      content={tooltips ? subscriber.session_id : undefined}
                      keyboardOwner={nameLink(subscriber.session_id)}
                    >
                      <span
                        ref={(node) => {
                          nameLink(subscriber.session_id).current =
                            node?.querySelector<HTMLElement>("a[href]") ?? null;
                        }}
                      >
                        <AgentName
                          sessionId={subscriber.session_id}
                          storedTitle={subscriber.title}
                        />
                      </span>
                    </Tooltip>
                    <Timestamp at={new Date(subscriber.last_seen).toISOString()} ownStop />
                  </RowMetadata>
                  {subscriber.removable ? null : (
                    <RowState>
                      {page === null ? (
                        <span className="type-meta italic">via {subscriber.via}</span>
                      ) : (
                        <span className="type-meta italic" {...page.pageChrome}>
                          {page.STATE_LINES.subscription_wider}
                        </span>
                      )}
                    </RowState>
                  )}
                </RowGrid>
              </Row>
              {subscriber.removable || !tooltips ? (
                unsubscribe
              ) : (
                <Tooltip content={subscriptionExplanation(subscriber.via)}>
                  {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the disabled-only tooltip's stop, which no press activates. */}
                  {/* biome-ignore lint/a11y/useSemanticElements: the named group announces the unavailable control without changing the row's layout. */}
                  <span aria-label="Unsubscribe" className="inline-flex" role="group" tabIndex={0}>
                    {unsubscribe}
                  </span>
                </Tooltip>
              )}
            </li>
          );
        })}
      </ul>
      {confirming === undefined ? null : (
        <UnsubscribeDialog
          message={`Unsubscribe ${confirmingLabel} from ${ownerLabel}? They will be told.`}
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
