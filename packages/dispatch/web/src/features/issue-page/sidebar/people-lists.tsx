import { Property } from "@legion/design/compositions";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type Ref,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { pressOfWrite, type WritePress } from "../../../components/focus-place";
import { ListMoreControl } from "../../../components/ShowMore";
import { useLeavingWatch } from "../../../hooks/useFocusHandOff";
import { SubscribedAgents, subscriberProperty } from "../../issue/SubscribedAgents";
import { UNSUBSCRIBE_SENDING, unsubscribeFailure } from "../../issue/unsubscribe-words";
import { parseIssuePath } from "../../refs/page-routes";
import { focusIsLoose } from "../../shell/roving";
import { pressStillReaders } from "../../writes/write-store";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "../details-error";
import { useListPages } from "../details-leaves";
import { IssueCollaboratorList } from "../IssueCollaboratorList";
import { authorText, pageChrome } from "../page-structure";
import { STATE_LINES } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { useFollowing } from "../slots/following";
import { useIssueSubscribers } from "../useIssueSubscribers";
import { rowMarks } from "./group-parts";
import { OpensDetailsAt } from "./refusal-opens";

export const COUNT_THEM = "Count them";

interface DrawnUnsubscribe {
  readonly control: HTMLButtonElement;
  readonly subscriber: string | undefined;
}

export function PeopleLists({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const { pathname } = useLocation();
  const following = useFollowing();
  const opensCollaborators = parseIssuePath(pathname)?.kind === "collaborators";
  return (
    <PeopleRows collaboratorsFollowing={opensCollaborators ? following : undefined} issue={issue} />
  );
}

function CountControl({
  count,
  expanded,
  label,
  onPress,
  ref,
}: {
  count: number | undefined;
  expanded: boolean;
  label: string;
  onPress: () => void;
  ref: Ref<HTMLButtonElement>;
}): ReactNode {
  return (
    <PaletteScope name="page">
      <span className="flex min-h-9 md:min-h-7">
        <TextButton
          aria-expanded={expanded}
          aria-label={count === undefined ? undefined : `${label} ${count}`}
          onClick={onPress}
          ref={ref}
          wrap
          {...pageChrome}
        >
          {count === undefined ? COUNT_THEM : <span {...authorText}>{count}</span>}
        </TextButton>
      </span>
    </PaletteScope>
  );
}

const PeopleRows = memo(function PeopleRows({
  collaboratorsFollowing,
  issue,
}: {
  readonly collaboratorsFollowing: string | undefined;
  readonly issue: IssueDetails;
}): ReactNode {
  const subscribers = useIssueSubscribers(issue.key);
  const refused = subscribers.unsubscribe.variables;
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [collaboratorsOpen, setCollaboratorsOpen] = useState(collaboratorsFollowing !== undefined);
  useEffect(() => {
    if (collaboratorsFollowing !== undefined) setCollaboratorsOpen(true);
  }, [collaboratorsFollowing]);
  const collaborators = useQuery({
    ...issueCollaboratorsQuery(issue.key),
    enabled: collaboratorsOpen,
  });
  const collaboratorCount =
    collaborators.data === undefined
      ? undefined
      : (collaborators.data.people ?? []).length + (collaborators.data.agents ?? []).length;
  const subscribersRow = useRef<HTMLDivElement>(null);
  const subscribersControl = useRef<HTMLButtonElement>(null);
  const collaboratorsControl = useRef<HTMLButtonElement>(null);
  const subscriberPages = useListPages();
  const drawnUnsubscribes = (): readonly DrawnUnsubscribe[] =>
    [...(subscribersRow.current?.querySelectorAll("li") ?? [])].flatMap((row) => {
      const control = row.querySelector<HTMLButtonElement>(":scope > button");
      return control === null ? [] : [{ control, subscriber: row.dataset.detailsProperty }];
    });
  const writing = subscribers.unsubscribe.isPending ? refused : undefined;
  const afterRetry = () =>
    drawnUnsubscribes().find(
      ({ subscriber }) => writing !== undefined && subscriber === subscriberProperty(writing)
    )?.control ?? subscribersControl.current;
  const readRetry = useRetryHandOff(afterRetry);
  const writeRetry = useRetryHandOff(afterRetry);
  const focusInRow = useLeavingWatch<Element>();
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
    if (focusInRow.held() !== gone) return;
    focusInRow.take();
    if (!focusIsLoose(subscribersRow.current)) return;
    const removable = new Set(
      subscribers.rows.flatMap((row) => (row.removable ? [subscriberProperty(row.session_id)] : []))
    );
    const canPress = ({ subscriber }: DrawnUnsubscribe) =>
      subscriber !== undefined && removable.has(subscriber);
    const next = now.slice(at).find(canPress) ?? now.slice(0, at).reverse().find(canPress);
    (next?.control ?? subscribersControl.current)?.focus();
  });
  return (
    <>
      <Property
        label={PROPERTY_LABELS.subscribers}
        marks={rowMarks(PROPERTY_LABELS.subscribers, "subscribers")}
      >
        {/* biome-ignore lint/a11y/noStaticElementInteractions: the handler only notes which of the row's controls holds the focus, so the row needs no role of its own. */}
        <div
          className="flex min-w-0 flex-col items-start gap-1"
          onFocus={(event) =>
            focusInRow.start(
              event.target,
              (node) => subscribersRow.current?.contains(node) === true
            )
          }
          ref={subscribersRow}
        >
          <CountControl
            count={subscribers.counted ? subscribers.rows.length : undefined}
            expanded={subscribersOpen}
            label={PROPERTY_LABELS.subscribers}
            onPress={() => setSubscribersOpen((open) => !open)}
            ref={subscribersControl}
          />
          {subscribersOpen ? (
            <>
              <SubscribedAgents
                drawn={subscriberPages.drawn}
                onUnsubscribe={(sessionId) => {
                  unsubscribing.current = { press: pressOfWrite(), session: sessionId };
                  subscribers.unsubscribe.mutate(sessionId);
                }}
                ownerLabel={issue.key}
                subscribers={subscribers.rows}
                unsubscribing={writing}
              />
              <ListMoreControl
                more={subscriberPages.more(subscribers.rows.length, {
                  entry: (index) => subscribersRow.current?.querySelectorAll("li")[index],
                })}
              />
            </>
          ) : null}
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
          {unsubscribeRefusal === null ? null : <OpensDetailsAt row="subscribers" />}
          {unsubscribeRefusal === null ? null : (
            <DetailsErrorLine
              failure={unsubscribeRefusal.count}
              message={unsubscribeFailure(unsubscribeRefusal.error)}
              onRetry={() => {
                if (!subscribers.unsubscribe.isPending) subscribers.unsubscribe.retry();
              }}
              refused={subscribers.unsubscribe.isPending ? UNSUBSCRIBE_SENDING : undefined}
              {...writeRetry}
            />
          )}
        </div>
      </Property>
      <Property
        label={PROPERTY_LABELS.collaborators}
        marks={rowMarks(PROPERTY_LABELS.collaborators, "collaborators")}
      >
        <div className="flex min-w-0 flex-col items-start gap-1">
          <CountControl
            count={collaboratorCount}
            expanded={collaboratorsOpen}
            label={PROPERTY_LABELS.collaborators}
            onPress={() => setCollaboratorsOpen((open) => !open)}
            ref={collaboratorsControl}
          />
          {collaboratorsOpen ? (
            <div className="w-full" {...authorText}>
              <IssueCollaboratorList issueKey={issue.key} owner={collaboratorsControl} />
            </div>
          ) : null}
        </div>
      </Property>
    </>
  );
});
