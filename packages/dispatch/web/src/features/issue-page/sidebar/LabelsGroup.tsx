import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { IssueDetails } from "../../../api/types";
import { IssueLabels } from "../../issue/IssueLabels";
import { PROPERTY_LABELS } from "../property-labels";
import type { IssueHeaderWrites } from "../useIssueHeaderWrites";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";
import { OpensDetailsAt } from "./refusal-opens";

export function LabelsGroup({
  fold,
  isClosed,
  issue,
  writes,
}: {
  fold: PropertyGroupFold;
  isClosed: boolean;
  issue: IssueDetails;
  writes: Pick<IssueHeaderWrites, "labels">;
}): ReactNode {
  const labels = issue.labels ?? [];
  const removeLabelsOnly = isClosed && issue.status === "done";
  const refused = writes.labels.isError && writes.labels.variables?.issueKey === issue.key;
  return (
    <PropertyGroup fold={fold} id={groupId("labels")} title={GROUP_TITLES.labels}>
      {refused ? <OpensDetailsAt row="labels" /> : null}
      <Property
        label={PROPERTY_LABELS.labels}
        labelShown={false}
        marks={rowMarks(PROPERTY_LABELS.labels, "labels")}
      >
        <IssueLabels
          chip="details"
          disabled={isClosed && !removeLabelsOnly}
          externalLinks={issue.external_links ?? []}
          issueKey={issue.key}
          key={removeLabelsOnly ? "remove-only" : "normal"}
          labels={labels}
          onSave={(next) => writes.labels.mutateAsync({ issueKey: issue.key, labels: next })}
          project={issue.project}
          removeOnly={removeLabelsOnly}
          saving={writes.labels.isPending}
          variant="rail"
        />
      </Property>
    </PropertyGroup>
  );
}
