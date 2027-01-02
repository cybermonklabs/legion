import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { IssueDetails } from "../../../api/types";
import { Timestamp } from "../../../components/list/age";
import { AgentName } from "../../refs/AgentName";
import { NoValue } from "../details-leaves";
import { authorText } from "../page-structure";
import { PROPERTY_LABELS } from "../property-labels";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";

export const UPDATED_LABEL = "Updated";

export function AboutGroup({
  fold,
  issue,
}: {
  fold: PropertyGroupFold;
  issue: IssueDetails;
}): ReactNode {
  return (
    <PropertyGroup fold={fold} id={groupId("about")} title={GROUP_TITLES.about}>
      <Property label={PROPERTY_LABELS.opened_by} marks={rowMarks(PROPERTY_LABELS.opened_by)}>
        {issue.created_by == null ? (
          <NoValue />
        ) : (
          <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-2" {...authorText}>
            <AgentName actor={issue.created_by} author inline />
            <Timestamp at={issue.created_at} />
          </span>
        )}
      </Property>
      <Property label={UPDATED_LABEL} marks={rowMarks(UPDATED_LABEL)}>
        <Timestamp at={issue.updated_at} />
      </Property>
    </PropertyGroup>
  );
}
