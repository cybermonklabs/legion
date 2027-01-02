import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { Fragment } from "react";
import { Link } from "react-router-dom";
import { focusVisibleRing } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { authorText } from "./page-marks";

interface WaitLabel {
  readonly ref: string;
  readonly name: string;
  readonly issueKey: string | undefined;
}

export function MilestoneWaitLabels({
  waits,
  sameIssue,
  tabbable = true,
}: {
  waits: Partial<MilestoneRead["waits_for"]> | undefined;
  sameIssue?: readonly Pick<MilestoneRead, "id" | "name">[];
  tabbable?: boolean;
}) {
  const labels: WaitLabel[] = (sameIssue ?? []).map(({ id, name }) => ({
    ref: id,
    name,
    issueKey: undefined,
  }));
  for (const wait of waits?.milestone_details ?? []) {
    const qualified = wait.ref.includes("/");
    if (
      (!qualified && sameIssue !== undefined) ||
      wait.missing ||
      wait.name === null ||
      wait.done_at !== null ||
      wait.issue_closed_at !== null ||
      wait.issue_status === "done"
    ) {
      continue;
    }
    labels.push({
      ref: wait.ref,
      name: wait.name,
      issueKey: qualified ? wait.issue_key : undefined,
    });
  }
  const omitted = waits?.omitted_milestones ?? 0;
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
      {omitted === 0 ? null : `${labels.length === 0 ? "" : " "}and ${omitted} more`}
    </span>
  );
}
