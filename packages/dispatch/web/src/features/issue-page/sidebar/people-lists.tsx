import { Property } from "@legion/design/compositions";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type Ref, useEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { parseIssuePath } from "../../refs/page-routes";
import { useSaidFailure } from "../details-error";
import { IssueCollaboratorList } from "../IssueCollaboratorList";
import { authorText, pageChrome } from "../page-structure";
import { PROPERTY_LABELS } from "../property-labels";
import { useFollowing } from "../slots/following";
import { SubscribersList } from "../subscribers-list";
import { useTabsHoldHistory } from "../tabs-hold-history";
import { useIssueSubscribers } from "../useIssueSubscribers";
import { rowMarks } from "./group-parts";
import { OpensDetailsAt } from "./refusal-opens";

export const COUNT_THEM = "Count them";

export function PeopleLists({ issue }: { readonly issue: IssueDetails }): ReactNode {
  const { pathname } = useLocation();
  const following = useFollowing();
  const opensCollaborators =
    !useTabsHoldHistory() && parseIssuePath(pathname)?.kind === "collaborators";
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
  const subscribersControl = useRef<HTMLButtonElement>(null);
  const collaboratorsControl = useRef<HTMLButtonElement>(null);
  return (
    <>
      <Property
        label={PROPERTY_LABELS.subscribers}
        marks={rowMarks(PROPERTY_LABELS.subscribers, "subscribers")}
      >
        <div className="flex min-w-0 flex-col items-start gap-1">
          <CountControl
            count={subscribers.counted ? subscribers.rows.length : undefined}
            expanded={subscribersOpen}
            label={PROPERTY_LABELS.subscribers}
            onPress={() => setSubscribersOpen((open) => !open)}
            ref={subscribersControl}
          />
          <SubscribersList
            issueKey={issue.key}
            open={subscribersOpen}
            opener={subscribersControl}
            subscribers={subscribers}
          />
          {unsubscribeRefusal === null ? null : <OpensDetailsAt row="subscribers" />}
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
