import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useState } from "react";

import {
  api,
  askFollowerRequest,
  isFollowerNotFound,
  removedEvenIfGone,
  unsubscribeArtifactRequest,
  unsubscribeIssueRequest,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { Ask, AskFollower, IssueDetails, Subscriber } from "../../api/types";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useIsHuman } from "../../hooks/useIsHuman";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { RouteReachUnknownMarker, UnreachableRouteMarker } from "../issue/RouteReach";
import { requestedFirst } from "../issue/SubscribedAgents";
import { UnsubscribeDialog } from "../issue/UnsubscribeDialog";
import {
  UNFOLLOW_WHILE_REQUESTED,
  UNSUBSCRIBE,
  UNSUBSCRIBE_REQUESTED,
  UNSUBSCRIBE_REQUESTED_NOTE,
  UNSUBSCRIBE_SENDING,
  unsubscribeFailure,
  unsubscribeQuestion,
  unsubscribeWiderTooltip,
  unsubscribeWriteName,
} from "../issue/unsubscribe-words";
import { subscribersOf, unsubscribeWrite } from "../issue/unsubscribe-write";
import { AgentName, useAgentText } from "../refs/AgentName";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { sessionChipClassName, sessionRemoveButtonClassName } from "../refs/SessionChip";
import { endedWithoutVerdict, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useListedWrite } from "../writes/useListedWrite";

const removeAskFollower = (askId: string, sessionId: string, bounds: WriteBounds): Promise<void> =>
  api.removeAskFollower(askId, sessionId, bounds);

const followersOf = (askId: string) => `followers:${askId}`;

const EMPTY_SUBSCRIBERS: readonly Subscriber[] = [];

const RECIPIENTS_NOT_LOADED = "Could not load the recipients.";

type AskOwner = Pick<Ask, "artifact_id" | "issue_key">;

interface OwnerSubscription {
  id: string;
  label: string;
  list: () => Promise<Subscriber[]>;
  noun: "issue" | "document";
  remove: (sessionId: string, bounds: WriteBounds) => Promise<void>;
  request: (sessionId: string) => WriteRequest<void>;
}

function ownerSubscription(owner: AskOwner): OwnerSubscription | undefined {
  if (owner.issue_key !== null) {
    const key = owner.issue_key;
    return {
      id: key,
      label: key,
      list: () => api.getIssueSubscribers(key),
      noun: "issue",
      remove: (sessionId, bounds) => api.unsubscribeIssueSession(key, sessionId, bounds),
      request: (sessionId) => unsubscribeIssueRequest(key, sessionId),
    };
  }
  if (owner.artifact_id !== undefined && owner.artifact_id !== null) {
    const id = owner.artifact_id;
    return {
      id,
      label: "this document",
      list: () => api.getArtifactSubscribers(id),
      noun: "document",
      remove: (sessionId, bounds) => api.unsubscribeArtifactSession(id, sessionId, bounds),
      request: (sessionId) => unsubscribeArtifactRequest(id, sessionId),
    };
  }
  return undefined;
}

export interface AskRecipientsProps {
  askId: string;
  claimant: string | null;
  followers: readonly AskFollower[];
  owner: AskOwner;
  removeFollower?: (askId: string, sessionId: string, bounds: WriteBounds) => Promise<void>;
  route: string | null;
  routeHolder: string | null;
  routeStatus: IssueDetails["route_status"];
}

export interface IssueReachRow {
  id: string;
  reaches: boolean;
  reachUnknown?: true;
  via: string;
}

export interface Reach {
  count: number;
  issueRows: IssueReachRow[];
  routeSession: string | undefined;
  subscribers: Subscriber[];
  unknownRoute: boolean;
}

export function reachLabel({ count, unknownRoute }: Pick<Reach, "count" | "unknownRoute">): string {
  return unknownRoute ? `Reaches ${count} + route (unknown)` : `Reaches ${count}`;
}

export function reachRows({
  claimant,
  followers,
  route,
  routeHolder,
  routeStatus,
  subscribers: subscriberRows,
}: {
  claimant: string | null;
  followers: readonly AskFollower[];
  route: string | null;
  routeHolder: string | null;
  routeStatus: IssueDetails["route_status"];
  subscribers: readonly Subscriber[];
}): Reach {
  const listed = new Set(followers.map((follower) => follower.session_id));
  const subscribers = requestedFirst(
    subscriberRows.filter((subscriber) => !listed.has(subscriber.session_id))
  );
  for (const subscriber of subscribers) {
    listed.add(subscriber.session_id);
  }
  const issueRows: IssueReachRow[] = [];
  const unknown = route !== null && routeStatus === "unknown";
  const addIssueRow = (sessionId: string, via: string, reachUnknown = false): void => {
    if (listed.has(sessionId)) {
      return;
    }
    listed.add(sessionId);
    issueRows.push(
      reachUnknown
        ? { id: sessionId, reaches: true, reachUnknown, via }
        : { id: sessionId, reaches: true, via }
    );
  };
  if (claimant !== null) {
    addIssueRow(claimant, "via claim");
  }
  const role = route?.startsWith("role:") === true;
  const routeSession =
    routeHolder ?? (route?.startsWith("session:") ? route.slice("session:".length) : undefined);
  if (routeSession !== undefined) {
    addIssueRow(routeSession, role ? `via route (${route})` : "via route", unknown);
  } else if (route !== null && role) {
    issueRows.push(
      unknown
        ? { id: route, reaches: false, reachUnknown: true, via: "via route" }
        : { id: route, reaches: false, via: "via route" }
    );
  }
  return {
    count: listed.size,
    issueRows,
    routeSession,
    subscribers,
    unknownRoute: unknown && role && routeSession === undefined,
  };
}

type Confirming =
  | { kind: "follower"; sessionId: string }
  | { kind: "subscriber"; sessionId: string; subscription: OwnerSubscription };

export function AskRecipients({
  askId,
  claimant,
  followers,
  owner,
  removeFollower = removeAskFollower,
  route,
  routeHolder,
  routeStatus,
}: AskRecipientsProps): ReactNode {
  const queryClient = useQueryClient();
  const subscription = ownerSubscription(owner);
  const subscribed = !useContext(ReferenceReadsHeld);
  const human = useIsHuman({ subscribed });
  const readsSubscribers = subscription !== undefined && human;
  const subscribersQuery = useQuery({
    enabled: readsSubscribers,
    queryKey: ["subscribers", subscription?.id],
    queryFn: () => {
      if (subscription === undefined) {
        throw new Error("Ask recipients query requires an owner.");
      }
      return subscription.list();
    },
    staleTime: 30_000,
    subscribed,
  });
  const subscriberRows = subscribersQuery.data ?? EMPTY_SUBSCRIBERS;
  const tooltips = useTooltips();
  const { count, issueRows, routeSession, subscribers, unknownRoute } = reachRows({
    claimant,
    followers,
    route,
    routeHolder,
    routeStatus,
    subscribers: subscriberRows,
  });
  const counted = !readsSubscribers || (!subscribersQuery.isPending && !subscribersQuery.isError);
  const [confirming, setConfirming] = useState<Confirming | undefined>(undefined);
  const text = useAgentText(confirming?.sessionId);
  const [unfollowUnsettled, holdUnfollowThrough] = useReadBound(["ask-thread", askId]);
  const [unsubscribeUnsettled, holdUnsubscribeThrough] = useReadBound([
    "subscribers",
    subscription?.id,
  ]);
  const unsettled = unfollowUnsettled ?? unsubscribeUnsettled;
  const rereadFollowers = (askOfPress: string) =>
    holdUnfollowThrough(invalidateWaitingForPaused(queryClient, ["ask-thread", askOfPress]), null);
  const unfollowPress = useKeyedWrite({
    request: (press: { askId: string; sessionId: string }) =>
      askFollowerRequest(press.askId, press.sessionId),
    target: () => undefined,
    write: (press, bounds) =>
      removedEvenIfGone(removeFollower(press.askId, press.sessionId, bounds), isFollowerNotFound),
    label: (press) => `${text.cached.sessionText(press.sessionId, undefined)} taken off this ask`,
    reread: (press) => rereadFollowers(press.askId),
    subject: (press) => followersOf(press.askId),
  });
  const unfollow = useListedWrite(unfollowPress, {
    agentOf: ({ sessionId }) => sessionId,
    reread: () => rereadFollowers(askId),
    subject: followersOf(askId),
  });
  const rereadSubscribers = (id: string | undefined) =>
    holdUnsubscribeThrough(invalidateWaitingForPaused(queryClient, ["subscribers", id]), null);
  const unsubscribePress = useKeyedWrite({
    ...unsubscribeWrite,
    request: (press: { sessionId: string; subscription: OwnerSubscription }) =>
      press.subscription.request(press.sessionId),
    write: (press, bounds) => press.subscription.remove(press.sessionId, bounds),
    label: (press) =>
      unsubscribeWriteName(
        text.cached.sessionText(
          press.sessionId,
          subscribers.find((row) => row.session_id === press.sessionId)?.title
        ),
        press.subscription.label
      ),
    reread: (press) => rereadSubscribers(press.subscription.id),
    subject: (press) => subscribersOf(press.subscription.id),
  });
  const unsubscribe = useListedWrite(unsubscribePress, {
    agentOf: ({ sessionId }) => sessionId,
    reread: () => rereadSubscribers(subscription?.id),
    subject: subscription === undefined ? undefined : subscribersOf(subscription.id),
  });
  const unfollowHeld = useHeldThroughAnswer(unfollow.isPending);
  const unsubscribeHeld = useHeldThroughAnswer(unsubscribe.isPending);
  const unfollowing = unfollow.variables;
  const unsubscribing = unsubscribe.variables;

  if (
    followers.length === 0 &&
    issueRows.length === 0 &&
    subscribers.length === 0 &&
    !subscribersQuery.isError &&
    !unsubscribe.isError
  ) {
    return null;
  }

  const followerLabel = (sessionId: string): string =>
    text.cached.sessionText(sessionId, undefined);
  const issueReach = (sessionId: string): string | undefined => {
    if (sessionId === claimant) {
      return "A person's answer and replies still reach them through the claim.";
    }
    if (sessionId === routeSession) {
      return "A person's answer and replies still reach them through the route.";
    }
    if (unknownRoute) {
      return "A person's answer and replies may still reach them through the route: Dispatch could not tell who holds it.";
    }
    return undefined;
  };
  const stillReachesUnfollowed = (sessionId: string): string => {
    const row = subscriberRows.find((each) => each.session_id === sessionId);
    if (row?.unsubscribe_requested === true) {
      return issueReach(sessionId) ?? UNFOLLOW_WHILE_REQUESTED;
    }
    if (subscription !== undefined && row !== undefined) {
      return `Its answer and replies still reach them through the ${subscription.noun} subscription.`;
    }
    return issueReach(sessionId) ?? "Its answer and replies will no longer reach them.";
  };

  return (
    <section aria-label="Recipients">
      <h3 className={`text-xs font-semibold ${textMutedOnSurface}`}>
        {counted ? reachLabel({ count, unknownRoute }) : "Recipients"}
      </h3>
      {followers.length === 0 ? null : (
        <ul aria-label="Followers" className="mt-2 flex flex-wrap gap-2">
          {followers.map((follower) => (
            <li className={sessionChipClassName} key={follower.session_id}>
              <span title={tooltips ? follower.session_id : undefined}>
                <AgentName sessionId={follower.session_id} storedTitle={undefined} />
              </span>
              <button
                className={sessionRemoveButtonClassName}
                {...heldPress(unfollowHeld, () =>
                  setConfirming({ kind: "follower", sessionId: follower.session_id })
                )}
                type="button"
              >
                {unfollow.isPending && unfollowing === follower.session_id
                  ? "Unfollowing…"
                  : "Unfollow"}
              </button>
            </li>
          ))}
        </ul>
      )}
      {issueRows.length === 0 ? null : (
        <ul aria-label="Via claim or route" className="mt-2 flex flex-wrap gap-2">
          {issueRows.map((row) => (
            <li className={sessionChipClassName} key={`${row.via}:${row.id}`}>
              {row.reaches ? (
                <span title={tooltips ? row.id : undefined}>
                  <AgentName sessionId={row.id} storedTitle={undefined} />
                </span>
              ) : (
                <span title={tooltips ? row.id : undefined}>{row.id}</span>
              )}
              <span className="text-xs italic">{row.via}</span>
              {row.reachUnknown ? (
                <RouteReachUnknownMarker />
              ) : row.reaches ? null : (
                <UnreachableRouteMarker
                  issue={{
                    route: row.id,
                    route_holder: null,
                    route_status: routeStatus,
                    route_status_reason: null,
                  }}
                />
              )}
            </li>
          ))}
        </ul>
      )}
      {subscription === undefined || subscribers.length === 0 ? null : (
        <>
          <p className={`mt-1.5 text-xs italic ${textMutedOnSurface}`}>
            via {subscription.noun} subscription
          </p>
          <ul
            aria-label={`Via ${subscription.noun} subscription`}
            className="mt-1 flex flex-wrap gap-2"
          >
            {subscribers.map((subscriber) => (
              <li className={sessionChipClassName} key={subscriber.session_id}>
                <span title={tooltips ? subscriber.session_id : undefined}>
                  <AgentName sessionId={subscriber.session_id} storedTitle={subscriber.title} />
                </span>
                {subscriber.unsubscribe_requested === true ? (
                  <span className="text-xs italic">{UNSUBSCRIBE_REQUESTED}</span>
                ) : subscriber.removable ? (
                  <button
                    className={sessionRemoveButtonClassName}
                    {...heldPress(unsubscribeHeld, () =>
                      setConfirming({
                        kind: "subscriber",
                        sessionId: subscriber.session_id,
                        subscription,
                      })
                    )}
                    type="button"
                  >
                    {unsubscribe.isPending && unsubscribing === subscriber.session_id
                      ? UNSUBSCRIBE_SENDING
                      : UNSUBSCRIBE}
                  </button>
                ) : (
                  <span
                    className="text-xs italic"
                    title={tooltips ? unsubscribeWiderTooltip(subscriber.via) : undefined}
                  >
                    via {subscriber.via}
                  </span>
                )}
              </li>
            ))}
          </ul>
          {subscribers.some((subscriber) => subscriber.unsubscribe_requested === true) ? (
            <p className={`mt-2 text-xs ${textMutedOnSurface}`}>{UNSUBSCRIBE_REQUESTED_NOTE}</p>
          ) : null}
        </>
      )}
      {subscribersQuery.isError ? (
        <div className="mt-2">
          <QueryError
            error={subscribersQuery.error}
            message="Subscribers unavailable — Envoy listener unreachable."
            onRetry={() => subscribersQuery.refetch()}
            retrying={subscribersQuery.isFetching}
          />
        </div>
      ) : null}
      {unfollow.isError ? (
        <div className="mt-2">
          <QueryError
            message={
              unfollow.error !== null && endedWithoutVerdict(unfollow.error)
                ? stoppedWriteNote("the unfollow", "made", {
                    method: "DELETE",
                    stopped: unfollow.error,
                  })
                : "Could not unfollow."
            }
            onRetry={unfollow.retry}
            retrying={unfollow.isPending}
          />
        </div>
      ) : null}
      {unsubscribe.isError ? (
        <div className="mt-2">
          <QueryError
            message={unsubscribeFailure(unsubscribe.error)}
            onRetry={unsubscribe.retry}
            retrying={unsubscribe.isPending}
          />
        </div>
      ) : null}
      {unsettled === undefined ? null : (
        <div className="mt-2">
          <QueryError message={`${RECIPIENTS_NOT_LOADED} ${unsettled}.`} />
        </div>
      )}
      {confirming === undefined ? null : confirming.kind === "follower" ? (
        <UnsubscribeDialog
          label="Unfollow"
          message={`Unfollow ${followerLabel(confirming.sessionId)} from this ask? ${stillReachesUnfollowed(
            confirming.sessionId
          )} They will be told.`}
          onCancel={() => setConfirming(undefined)}
          onConfirm={() => {
            unfollow.mutate({ askId, sessionId: confirming.sessionId });
            setConfirming(undefined);
          }}
        />
      ) : (
        <UnsubscribeDialog
          message={unsubscribeQuestion(
            text.sessionText(
              confirming.sessionId,
              subscribers.find((row) => row.session_id === confirming.sessionId)?.title
            ),
            confirming.subscription.label,
            issueReach(confirming.sessionId)
          )}
          onCancel={() => setConfirming(undefined)}
          onConfirm={() => {
            unsubscribe.mutate({
              sessionId: confirming.sessionId,
              subscription: confirming.subscription,
            });
            setConfirming(undefined);
          }}
        />
      )}
    </section>
  );
}
