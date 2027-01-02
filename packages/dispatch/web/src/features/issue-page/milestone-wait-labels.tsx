import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { Fragment } from "react";
import { Link } from "react-router-dom";
import { focusVisibleRing } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import {
  hiddenWaitWords,
  type MilestoneWaitLabel,
  openMilestoneWaitLabels,
} from "./milestone-waits";
import { authorText } from "./page-marks";

export function MilestoneWaitLabels({
  waits,
  sameIssue,
  tabbable = true,
}: {
  waits: Partial<MilestoneRead["waits_for"]> | undefined;
  sameIssue?: readonly Pick<MilestoneRead, "id" | "name">[];
  tabbable?: boolean;
}) {
  const labels = [
    ...(sameIssue ?? []).map(({ id, name }) => ({ ref: id, name, issueKey: undefined })),
    ...openMilestoneWaitLabels(waits).filter(
      (label) => sameIssue === undefined || label.issueKey !== undefined
    ),
  ];
  return (
    <MilestoneWaitLabelLine
      labels={labels}
      omitted={waits?.omitted_milestones ?? 0}
      tabbable={tabbable}
    />
  );
}

export function MilestoneWaitLabelLine({
  labels,
  omitted,
  tabbable = true,
}: {
  labels: readonly MilestoneWaitLabel[];
  omitted: number;
  tabbable?: boolean;
}) {
  if (labels.length === 0 && omitted === 0) return null;
  return (
    <span className="block break-words" data-milestone-wait-labels="">
      {labels.map(({ ref, name, issueKey }, index) => (
        <Fragment key={ref}>
          {index === 0 ? null : " · "}
          Needs{" "}
          {issueKey === undefined ? null : (
            <>
              <Link
                className={`rounded-xs font-semibold underline underline-offset-2 ${focusVisibleRing}`}
                tabIndex={tabbable ? 0 : -1}
                to={buildIssuePath({ kind: "issue", key: issueKey })}
              >
                {issueKey}
              </Link>
              {": "}
            </>
          )}
          <span {...authorText}>{name}</span>
        </Fragment>
      ))}
      {omitted === 0
        ? null
        : labels.length === 0
          ? hiddenWaitWords("milestone", omitted)
          : ` and ${omitted} more`}
    </span>
  );
}
