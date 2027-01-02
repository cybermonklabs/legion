import { Property } from "@legion/design/compositions";
import { DisclosureButton, PaletteScope } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type Ref, useEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { parseIssuePath } from "../../refs/page-routes";
import { GroupListPages } from "../details-leaves";
import { IssueCollaboratorList } from "../IssueCollaboratorList";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { useFollowing } from "../slots/following";
import { rowMarks } from "./group-parts";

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
        <DisclosureButton
          aria-label={`${label} ${count ?? CONTROL_LABELS.count_them}`}
          onClick={onPress}
          open={expanded}
          ref={ref}
          size="page"
          {...pageChrome}
        >
          {count === undefined ? CONTROL_LABELS.count_them : <span {...authorText}>{count}</span>}
        </DisclosureButton>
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
  const collaboratorsControl = useRef<HTMLButtonElement>(null);
  return (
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
            <GroupListPages>
              <IssueCollaboratorList issueKey={issue.key} owner={collaboratorsControl} />
            </GroupListPages>
          </div>
        ) : null}
      </div>
    </Property>
  );
});
