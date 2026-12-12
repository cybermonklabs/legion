import { type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { focusIsLoose } from "../shell/roving";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "./details-error";
import { useListPages } from "./details-leaves";
import { ISSUE_ACTIONS_BUTTON } from "./IssueActionsMenu";
import { ANSWER_LINES, STATE_LINES } from "./page-words";
import type { IssueSubscribers } from "./useIssueSubscribers";

/**
 * The agents that follow the issue, which the header's "⋯" opens under Agents following (the
 * design's 11.1 row 9, 11.3): each agent by name, how long ago it was last seen and its
 * Unsubscribe (`SubscribedAgents`), 20 at a time with Show more under them, and what the reader
 * is told where their read or an Unsubscribe failed (root R22), each with its Retry.
 *
 * A control of the list that the reader's own press takes away hands the focus on rather than let
 * it fall to the page, as Unpin in Pinned hands it on (`IssuePins.tsx`): an Unsubscribe the
 * reader pressed and confirmed, which goes with its agent's row once its write lands and the
 * agents are read again, to the Unsubscribe drawn in its place once the list is drawn again - the
 * next agent's, or the first of the next page's where the row was the last one drawn - else the
 * one before it; a Retry the reader pressed, which goes with its line once what it sent again has
 * landed or been read, to the Unsubscribe whose write is out (`useRetryHandOff`); each else to
 * the "⋯" that opened the list, the one control of the header that is drawn in every state. A
 * control that goes with no press of the reader's - an agent another session unsubscribes, a line
 * a read that answers on its own takes away - leaves the focus on the page's body, as on every
 * page of Dispatch, and nothing here takes it. The Confirm dialog gives the focus back to the
 * Unsubscribe it opened from itself (`useDialog`).
 */
export function HeaderFollowing({
  header,
  issueKey,
  list,
  subscribers,
}: {
  /** The header itself, which holds the "⋯" a lost control hands its focus to. */
  header: RefObject<HTMLElement | null>;
  issueKey: string;
  /** The list's box, shared with the header's keeper so only this list owns its hand-offs. */
  list: RefObject<HTMLDivElement | null>;
  subscribers: IssueSubscribers;
}): ReactNode {
  // The session the last Unsubscribe was for: where Dispatch refused it, Retry sends it again.
  const refused = subscribers.unsubscribe.variables;
  // The refusal the list says: the last Unsubscribe's, and still while the one its Retry sent
  // again is out, so the line, and its Retry with a reader's focus, stays until that one is
  // answered; a refusal that repeats is counted anew (`useSaidFailure`).
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const pages = useListPages();
  const actionsControl = () =>
    header.current?.querySelector<HTMLElement>(ISSUE_ACTIONS_BUTTON) ?? null;
  // Each agent's Unsubscribe as the page draws it now, in the list's order: `SubscribedAgents`
  // draws one row per agent, the first of `rows` the list's pages draw, its Unsubscribe its
  // button.
  const drawnUnsubscribes = () => [
    ...(list.current?.querySelectorAll<HTMLButtonElement>("li > button") ?? []),
  ];
  const afterRetry = () => {
    const writing = subscribers.unsubscribe.isPending ? refused : undefined;
    return (
      drawnUnsubscribes().find(
        (_, index) => writing !== undefined && subscribers.rows[index]?.session_id === writing
      ) ?? actionsControl()
    );
  };
  const readRetry = useRetryHandOff(afterRetry);
  const writeRetry = useRetryHandOff(afterRetry);
  // Leaving this list ends the original press's permission, even if a live update later
  // drops the reader's outside focus onto the body.
  const focusInList = useLeavingWatch<Element>();
  const unsubscribes = useRef<
    readonly { readonly control: HTMLButtonElement; readonly session: string | undefined }[]
  >([]);
  const unsubscribing = useRef<string | null>(null);
  useLayoutEffect(() => {
    const before = unsubscribes.current;
    const now = drawnUnsubscribes();
    unsubscribes.current = now.map((control, index) => ({
      control,
      session: subscribers.rows[index]?.session_id,
    }));
    const pressed = unsubscribing.current;
    if (pressed === null) return;
    if (subscribers.unsubscribe.isError) {
      unsubscribing.current = null;
      return;
    }
    const at = before.findIndex(({ session }) => session === pressed);
    const gone = before[at]?.control;
    if (gone === undefined || gone.isConnected) return;
    // A press belongs to the Unsubscribe it was made on: once that leaves, with the focus or not,
    // the press answers no later loss.
    unsubscribing.current = null;
    if (focusInList.held() !== gone) return;
    focusInList.take();
    if (!focusIsLoose(list.current)) return;
    const next =
      now.slice(at).find((control) => !control.disabled) ??
      now
        .slice(0, at)
        .reverse()
        .find((control) => !control.disabled);
    (next ?? actionsControl())?.focus();
  });
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only notes which of the list's controls the focus is on, so the box needs no role of its own.
    <div
      className="flex min-w-0 flex-col gap-2"
      onFocus={(event) => {
        focusInList.start(event.target, (node) => list.current?.contains(node) === true);
      }}
      ref={list}
    >
      <SubscribedAgents
        onUnsubscribe={(sessionId) => {
          unsubscribing.current = sessionId;
          subscribers.unsubscribe.mutate(sessionId);
        }}
        ownerLabel={issueKey}
        subscribers={subscribers.rows.slice(0, pages.drawn)}
      />
      {pages.more(subscribers.rows.length, (index) => list.current?.querySelectorAll("li")[index])}
      {/* Neither Retry is disabled while what it sent is out, since Chromium drops the focus of
          a focused button that turns disabled to the page: its line stays, the read's Retry
          reads busy and a press then joins the read that is out, and the write's Retry takes
          no press (`refused`) and a press then is dropped. Each failure is drawn afresh, so one
          that repeats in the same words is said again. */}
      {subscribers.error ? (
        <DetailsErrorLine
          error={subscribers.failure}
          failure={subscribers.errorUpdateCount}
          message={STATE_LINES.subscribers_unreadable}
          onRetry={subscribers.refetch}
          {...readRetry}
          retrying={subscribers.fetching}
        />
      ) : null}
      {unsubscribeRefusal === null ? null : (
        <DetailsErrorLine
          failure={unsubscribeRefusal.count}
          message={ANSWER_LINES.unsubscribe_failed}
          onRetry={
            refused === undefined
              ? undefined
              : () => {
                  if (!subscribers.unsubscribe.isPending) subscribers.unsubscribe.mutate(refused);
                }
          }
          refused={subscribers.unsubscribe.isPending}
          {...writeRetry}
        />
      )}
    </div>
  );
}
