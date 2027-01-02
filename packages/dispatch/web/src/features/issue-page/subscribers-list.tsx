import { type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { ListMoreControl } from "../../components/ShowMore";
import { useLeavingWatch, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { focusIsLoose } from "../../lib/roving";
import { SubscribedAgents, subscriberProperty, subscribersUnread } from "../issue/SubscribedAgents";
import { UNSUBSCRIBE_SENDING, unsubscribeFailure } from "../issue/unsubscribe-words";
import { pressStillReaders } from "../writes/write-store";
import { DetailsErrorLine, useSaidFailure } from "./details-error";
import { useListPages } from "./details-leaves";
import type { IssueSubscribers } from "./useIssueSubscribers";

interface DrawnUnsubscribe {
  readonly control: HTMLButtonElement;
  readonly subscriber: string | undefined;
}

export function SubscribersList({
  issueKey,
  open,
  opener,
  subscribers,
}: {
  readonly issueKey: string;
  readonly open: boolean;
  readonly opener: RefObject<HTMLElement | null>;
  readonly subscribers: IssueSubscribers;
}): ReactNode {
  const refused = subscribers.unsubscribe.variables;
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const retryUnsubscribe = subscribers.unsubscribe.retry;
  const box = useRef<HTMLDivElement>(null);
  const pages = useListPages();
  const drawnUnsubscribes = (): readonly DrawnUnsubscribe[] =>
    [...(box.current?.querySelectorAll("li") ?? [])].flatMap((row) => {
      const control = row.querySelector<HTMLButtonElement>(":scope > button");
      return control === null ? [] : [{ control, subscriber: row.dataset.detailsProperty }];
    });
  const writing = subscribers.unsubscribe.isPending ? refused : undefined;
  const afterRetry = () =>
    drawnUnsubscribes().find(
      ({ subscriber }) => writing !== undefined && subscriber === subscriberProperty(writing)
    )?.control ?? opener.current;
  const readRetry = useRetryHandOff(afterRetry);
  const writeRetry = useRetryHandOff(afterRetry);
  const focusInBox = useLeavingWatch<Element>();
  const unsubscribes = useRef<readonly DrawnUnsubscribe[]>([]);
  const unsubscribing = useRef<{ readonly press: WritePress; readonly session: string } | null>(
    null
  );
  useLayoutEffect(() => {
    const before = unsubscribes.current;
    const now = drawnUnsubscribes();
    unsubscribes.current = now;
    const pressed = unsubscribing.current;
    if (pressed === null) return;
    if (subscribers.unsubscribe.isError && !pressStillReaders(pressed.press)) {
      unsubscribing.current = null;
      return;
    }
    const at = before.findIndex(
      ({ subscriber }) => subscriber === subscriberProperty(pressed.session)
    );
    const gone = before[at]?.control;
    if (gone === undefined || gone.isConnected) return;
    unsubscribing.current = null;
    if (focusInBox.held() !== gone) return;
    focusInBox.take();
    if (!focusIsLoose(box.current)) return;
    const removable = new Set(
      subscribers.rows.flatMap((row) => (row.removable ? [subscriberProperty(row.session_id)] : []))
    );
    const canPress = ({ subscriber }: DrawnUnsubscribe) =>
      subscriber !== undefined && removable.has(subscriber);
    const next = now.slice(at).find(canPress) ?? now.slice(0, at).reverse().find(canPress);
    (next?.control ?? opener.current)?.focus();
  });
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the handler only notes which control of the list holds the focus
    <div
      className="contents"
      onFocus={(event) =>
        focusInBox.start(event.target, (node) => box.current?.contains(node) === true)
      }
      ref={box}
    >
      {open ? (
        <SubscribedAgents
          drawn={pages.drawn}
          incomplete={subscribers.incomplete}
          more={
            <ListMoreControl
              className="mt-1"
              more={pages.more(subscribers.rows.length, {
                entry: (index) => box.current?.querySelectorAll("li")[index],
              })}
            />
          }
          onUnsubscribe={(sessionId) => {
            unsubscribing.current = { press: pressOfWrite(), session: sessionId };
            subscribers.unsubscribe.mutate(sessionId);
          }}
          ownerLabel={issueKey}
          subscribers={subscribers.rows}
          unsubscribing={writing}
        />
      ) : null}
      {subscribers.error ? (
        <DetailsErrorLine
          error={subscribers.failure}
          failure={subscribers.errorUpdateCount}
          message={subscribersUnread(subscribers.failure)}
          onRetry={subscribers.refetch}
          {...readRetry}
          retrying={subscribers.fetching}
        />
      ) : null}
      {unsubscribeRefusal === null ? null : (
        <DetailsErrorLine
          failure={unsubscribeRefusal.count}
          message={unsubscribeFailure(unsubscribeRefusal.error)}
          onRetry={
            retryUnsubscribe &&
            (() => {
              if (!subscribers.unsubscribe.isPending) retryUnsubscribe();
            })
          }
          refused={subscribers.unsubscribe.isPending ? UNSUBSCRIBE_SENDING : undefined}
          {...writeRetry}
        />
      )}
    </div>
  );
}
