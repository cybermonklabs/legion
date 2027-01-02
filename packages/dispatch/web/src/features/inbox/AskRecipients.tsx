import type { Ask, AskFollower, AskRead, IssueDetails, Subscriber } from "@legion/contracts";
import { AGENT_MAY_BE_MISSING, countOfAgents } from "@legion/contracts/whole-list";
import { Button, Icon } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useRef, useState } from "react";
import {
  api,
  askFollowerRequest,
  isEnvoyUnavailable,
  type SubscriberList,
  subscribersIn,
  type WriteBounds,
} from "../../api/client";
import { useReadBound } from "../../api/read-bound";
import { dsGhostControl, PeopleIcon } from "../../components/design-controls";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { StripMeasure } from "../../components/strip-measure";
import { useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useIsHuman } from "../../hooks/useIsHuman";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { RouteReachUnknownMarker, UnreachableRouteMarker } from "../issue/RouteReach";
import { requestedFirst, subscriberProperty } from "../issue/SubscribedAgents";
import { UnsubscribeDialog } from "../issue/UnsubscribeDialog";
import {
  UNFOLLOW_MAY_BE_MISSING,
  UNFOLLOW_UNREAD,
  UNFOLLOW_WHILE_REQUESTED,
  UNFOLLOW_WIDER,
  UNSUBSCRIBE,
  UNSUBSCRIBE_REQUESTED,
  UNSUBSCRIBE_REQUESTED_NOTE,
  UNSUBSCRIBE_SENDING,
  unsubscribeFailure,
  unsubscribeQuestion,
  unsubscribeWiderTooltip,
} from "../issue/unsubscribe-words";
import {
  type Subscribed,
  subscribedDocument,
  subscribedIssue,
  useUnsubscribe,
} from "../issue/useUnsubscribe";
import { AgentName, useAgentText } from "../refs/AgentName";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { sessionChipClassName } from "../refs/SessionChip";
import { stoppedNote } from "../writes/keyed-write";
import { useListedWrite } from "../writes/useListedWrite";
import { unfollowWrite } from "./unfollow-write";

const removeAskFollower = (askId: string, sessionId: string, bounds: WriteBounds): Promise<void> =>
  api.removeAskFollower(askId, sessionId, bounds);

const followersOf = (askId: string) => `followers:${askId}`;

const RECIPIENTS_NOT_LOADED = "Could not load the recipients.";

function useStayedOn(id: string | undefined): boolean {
  const [stayed, setStayed] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (id === undefined) return;
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => setStayed(id);
    port2.postMessage(null);
    return () => port1.close();
  }, [id]);
  return id !== undefined && stayed === id;
}

type AskOwner = Pick<Ask, "artifact_id" | "issue_key">;

interface OwnerSubscription extends Subscribed {
  readonly list: () => Promise<SubscriberList>;
  readonly noun: "issue" | "document";
}

function ownerSubscription(owner: AskOwner): OwnerSubscription | undefined {
  if (owner.issue_key !== null) {
    const key = owner.issue_key;
    return {
      ...subscribedIssue(key),
      list: () => api.getIssueSubscribers(key),
      noun: "issue",
    };
  }
  if (owner.artifact_id !== undefined && owner.artifact_id !== null) {
    const id = owner.artifact_id;
    return {
      ...subscribedDocument(id, "this document"),
      list: () => api.getArtifactSubscribers(id),
      noun: "document",
    };
  }
  return undefined;
}

export interface AskRecipientsProps {
  askId: string;
  claimant: string | null;
  disclosure?: boolean;
  followers: readonly AskFollower[];
  followersUnread?: boolean;
  owner: AskOwner;
  removeFollower?: (askId: string, sessionId: string, bounds: WriteBounds) => Promise<void>;
  route: string | null;
  routeHolder: string | null;
  routeStatus: IssueDetails["route_status"];
  routeStatusReason: IssueDetails["route_status_reason"];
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

export function reachLabel({
  count,
  incomplete,
  unknownRoute,
}: Pick<Reach, "count" | "unknownRoute"> & { incomplete?: boolean }): string {
  const agents = countOfAgents(count, incomplete);
  return unknownRoute ? `Reaches ${agents} + route (unknown)` : `Reaches ${agents}`;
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

type Confirming = { askId: string; sessionId: string } & (
  | { kind: "follower" }
  | { kind: "subscriber"; subscription: OwnerSubscription }
);

export function AskReaches({
  ask,
  thread,
}: {
  ask: AskOwner & Pick<Ask, "id">;
  thread: AskRead | undefined;
}): ReactNode {
  return (
    <AskRecipients
      askId={ask.id}
      claimant={thread?.claimant ?? null}
      disclosure
      followers={thread?.followers ?? []}
      followersUnread={thread === undefined}
      owner={ask}
      route={thread?.route ?? null}
      routeHolder={thread?.route_holder ?? null}
      routeStatus={thread?.route_status ?? null}
      routeStatusReason={thread?.route_status_reason ?? null}
    />
  );
}

export function AskRecipients({
  askId,
  claimant,
  disclosure = false,
  followers,
  followersUnread = false,
  owner,
  removeFollower = removeAskFollower,
  route,
  routeHolder,
  routeStatus,
  routeStatusReason,
}: AskRecipientsProps): ReactNode {
  const subscription = ownerSubscription(owner);
  const subscribed = !useContext(ReferenceReadsHeld);
  const human = useIsHuman({ subscribed });
  const readsSubscribers = subscription !== undefined && human;
  const stayedOn = useStayedOn(subscription?.id);
  const subscribersQuery = useQuery({
    enabled: readsSubscribers && (stayedOn || !disclosure),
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
  const subscriberRows = subscribersIn(subscribersQuery.data);
  const incomplete = subscribersQuery.data?.incomplete === true;
  const tooltips = useTooltips();
  const { count, issueRows, routeSession, subscribers, unknownRoute } = reachRows({
    claimant,
    followers,
    route,
    routeHolder,
    routeStatus,
    subscribers: subscriberRows,
  });
  const counted =
    !followersUnread &&
    (!readsSubscribers || (!subscribersQuery.isPending && !subscribersQuery.isError));
  const [confirming, setConfirming] = useState<Confirming | undefined>(undefined);
  const asksAnother =
    confirming !== undefined &&
    (confirming.askId !== askId ||
      (confirming.kind === "subscriber" && confirming.subscription.id !== subscription?.id));
  if (asksAnother) setConfirming(undefined);
  const [opened, setOpened] = useState(false);
  const reachesRef = useRef<HTMLButtonElement>(null);
  const listed = !disclosure || opened;
  const text = useAgentText(confirming?.sessionId);
  const [unfollowUnsettled, holdUnfollowThrough] = useReadBound(["ask-thread", askId]);
  const [unsubscribeUnsettled, holdUnsubscribeThrough] = useReadBound([
    "subscribers",
    subscription?.id,
  ]);
  const unsettled = unfollowUnsettled ?? unsubscribeUnsettled;
  const unfollow = useListedWrite<string>({
    ...unfollowWrite,
    holdThrough: (read) => holdUnfollowThrough(read, null),
    label: ({ sessionId }) => `${text.cached.sessionText(sessionId, undefined)} taken off this ask`,
    list: askId,
    readOf: (ask) => ["ask-thread", ask],
    request: (press) => askFollowerRequest(press.list, press.sessionId),
    subjectOf: followersOf,
    write: (press, bounds) => removeFollower(press.list, press.sessionId, bounds),
  });
  const unsubscribe = useUnsubscribe(subscription, subscribers, (read) =>
    holdUnsubscribeThrough(read, null)
  );
  const unfollowHeld = useHeldThroughAnswer(unfollow.isPending);
  const unsubscribeHeld = useHeldThroughAnswer(unsubscribe.isPending);
  const unfollowing = unfollow.variables;
  const unsubscribing = unsubscribe.variables;

  if (
    followers.length === 0 &&
    issueRows.length === 0 &&
    subscribers.length === 0 &&
    !incomplete &&
    !subscribersQuery.isError &&
    ![unfollow, unsubscribe].some((press) => press.isPending || press.isError)
  ) {
    return null;
  }

  const followerLabel = (sessionId: string): string =>
    text.cached.sessionText(sessionId, undefined);
  const viaLabel = subscription === undefined ? "" : `via ${subscription.noun} subscription`;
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
    if (row?.via !== undefined) {
      return UNFOLLOW_WIDER;
    }
    if (row?.unsubscribe_requested === true) {
      return issueReach(sessionId) ?? UNFOLLOW_WHILE_REQUESTED;
    }
    if (subscription !== undefined && row !== undefined) {
      return `Its answer and replies still reach them through the ${subscription.noun} subscription.`;
    }
    const reach = issueReach(sessionId);
    if (reach !== undefined) {
      return reach;
    }
    if (readsSubscribers && subscribersQuery.data === undefined) {
      return UNFOLLOW_UNREAD;
    }
    return incomplete
      ? UNFOLLOW_MAY_BE_MISSING
      : "Its answer and replies will no longer reach them.";
  };

  const reaches = reachLabel({ count, incomplete, unknownRoute });
  const atLeast = incomplete || unknownRoute ? `${count}+` : String(count);
  const reachCount = incomplete && count === 0 ? "?" : atLeast;
  const heading = counted ? reaches : "Recipients";
  return (
    <section
      aria-label="Recipients"
      className={disclosure ? "min-w-0" : undefined}
      onKeyDown={(event) => {
        if (!opened || confirming !== undefined || event.key !== "Escape") return;
        if (inputMethodKey(event)) return;
        event.preventDefault();
        event.stopPropagation();
        setOpened(false);
        reachesRef.current?.focus({ preventScroll: true });
      }}
    >
      {disclosure ? (
        // biome-ignore lint/plugin/native-control: the Reaches disclosure, the card's ghost control (dsGhostControl: 8 px inset, 28 px tall, 36 px on touch) with a chevron; the design DisclosureButton draws another look and a triangle, and Button takes only a string child
        <button
          aria-expanded={opened}
          className={`${dsGhostControl} -ml-2 align-top ${textMutedOnSurface}`}
          data-ask-reaches=""
          onClick={() => setOpened((shown) => !shown)}
          ref={reachesRef}
          type="button"
        >
          <PeopleIcon className="hidden max-md:block" />
          <span className="grid tabular-nums *:col-start-1 *:row-start-1 max-md:sr-only">
            <span className="whitespace-nowrap">{heading}</span>
            <StripMeasure className="whitespace-nowrap" text="Recipients" />
            <StripMeasure
              className="whitespace-nowrap"
              text={subscribersQuery.isError || followersUnread ? heading : reaches}
            />
          </span>
          <span
            aria-hidden="true"
            className="hidden tabular-nums *:col-start-1 *:row-start-1 max-md:grid"
          >
            <span
              className="whitespace-nowrap before:content-[attr(data-reach-count)]"
              data-reach-count={counted ? reachCount : ""}
            />
            <StripMeasure
              className="whitespace-nowrap"
              text={subscribersQuery.isError || followersUnread ? "" : reachCount}
            />
          </span>
          <span className="max-md:hidden">
            <Icon name={opened ? "chevron-up" : "chevron-down"} />
          </span>
        </button>
      ) : (
        <h3 className={`text-xs font-semibold ${textMutedOnSurface}`}>{heading}</h3>
      )}
      {!listed || followers.length === 0 ? null : (
        <ul aria-label="Followers" className="mt-2 flex flex-wrap gap-2">
          {followers.map((follower) => (
            <li
              className={sessionChipClassName}
              data-details-property={subscriberProperty(follower.session_id)}
              key={follower.session_id}
            >
              <span title={tooltips ? follower.session_id : undefined}>
                <AgentName sessionId={follower.session_id} storedTitle={undefined} />
              </span>
              <Button
                onClick={
                  heldPress(unfollowHeld, () =>
                    setConfirming({ askId, kind: "follower", sessionId: follower.session_id })
                  ).onClick
                }
                pending={unfollowHeld}
                variant="secondary-compact"
              >
                {unfollow.isPending && unfollowing === follower.session_id
                  ? "Unfollowing…"
                  : "Unfollow"}
              </Button>
            </li>
          ))}
        </ul>
      )}
      {!listed || issueRows.length === 0 ? null : (
        <ul aria-label="Via claim or route" className="mt-2 flex flex-wrap gap-2">
          {issueRows.map((row) => (
            <li
              className={sessionChipClassName}
              data-details-property={row.reaches ? subscriberProperty(row.id) : undefined}
              key={`${row.via}:${row.id}`}
            >
              {row.reaches ? (
                <span title={tooltips ? row.id : undefined}>
                  <AgentName sessionId={row.id} storedTitle={undefined} />
                </span>
              ) : (
                <span title={tooltips ? row.id : undefined}>{row.id}</span>
              )}
              <span className="text-xs italic">{row.via}</span>
              {row.reachUnknown ? (
                <RouteReachUnknownMarker
                  issue={{ route, route_status_reason: routeStatusReason }}
                />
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
      {!listed || subscription === undefined || subscribers.length === 0 ? null : (
        <>
          <p className={`mt-2 text-xs italic ${textMutedOnSurface}`}>{viaLabel}</p>
          <ul
            aria-label={`Via ${subscription.noun} subscription`}
            className="mt-1 flex flex-wrap gap-2"
          >
            {subscribers.map((subscriber) => (
              <li
                className={sessionChipClassName}
                data-details-property={subscriberProperty(subscriber.session_id)}
                key={subscriber.session_id}
              >
                <span title={tooltips ? subscriber.session_id : undefined}>
                  <AgentName sessionId={subscriber.session_id} storedTitle={subscriber.title} />
                </span>
                {subscriber.unsubscribe_requested === true ? (
                  <span className="text-xs italic">{UNSUBSCRIBE_REQUESTED}</span>
                ) : subscriber.removable ? (
                  <Button
                    onClick={
                      heldPress(unsubscribeHeld, () =>
                        setConfirming({
                          askId,
                          kind: "subscriber",
                          sessionId: subscriber.session_id,
                          subscription,
                        })
                      ).onClick
                    }
                    pending={unsubscribeHeld}
                    variant="secondary-compact"
                  >
                    {unsubscribe.isPending && unsubscribing === subscriber.session_id
                      ? UNSUBSCRIBE_SENDING
                      : UNSUBSCRIBE}
                  </Button>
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
      {listed && incomplete ? (
        <p className={`mt-2 text-xs ${textMutedOnSurface}`}>{AGENT_MAY_BE_MISSING}</p>
      ) : null}
      {subscribersQuery.isError ? (
        <div className="mt-2">
          <QueryError
            error={subscribersQuery.error}
            message={
              isEnvoyUnavailable(subscribersQuery.error)
                ? "Subscribers unavailable — Envoy did not answer."
                : RECIPIENTS_NOT_LOADED
            }
            onRetry={() => subscribersQuery.refetch()}
            retrying={subscribersQuery.isFetching}
          />
        </div>
      ) : null}
      {unfollow.isError ? (
        <div className="mt-2">
          <QueryError
            message={
              stoppedNote({ error: unfollow.error, method: "DELETE" }, "the unfollow", "made") ??
              "Could not unfollow."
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
            unfollow.mutate(confirming.sessionId);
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
            unsubscribe.mutate(confirming.sessionId);
            setConfirming(undefined);
          }}
        />
      )}
    </section>
  );
}
