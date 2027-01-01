import { type ReactNode, useEffect, useRef, useState } from "react";

import type { Artifact, IssueDetails, UserState } from "../../../api/types";
import { pageLineBorder } from "../../../theme/shell-classes";
import { stateForIssue } from "../../issue/pins";
import { focusOnDocument } from "../../shell/roving";
import { DetailsFocusedNode, DetailsHistory } from "../details-more";
import type { IssueField } from "../IssueFieldForms";
import { IssuePins } from "../IssuePins";
import { useMarginDrawer } from "../margin-slot";
import { firstUsable } from "../usable-control";
import type { IssueHeaderWrites } from "../useIssueHeaderWrites";
import { AboutGroup } from "./AboutGroup";
import { CodeGroup } from "./CodeGroup";
import { groupHeading } from "./group-parts";
import { LabelsGroup } from "./LabelsGroup";
import { PeopleGroup } from "./PeopleGroup";
import { usePropertyFolds } from "./property-folds";
import { ReferencedByRow } from "./ReferencedByRow";
import { ReviewGroup } from "./ReviewGroup";
import { useRelationTitlesSettled } from "./relation-titles";
import { WhereItSitsGroup } from "./WhereItSitsGroup";

function usePainted(): boolean {
  const [painted, setPainted] = useState(false);
  useEffect(() => {
    if (painted) return;
    const frame = requestAnimationFrame(() => setPainted(true));
    return () => cancelAnimationFrame(frame);
  }, [painted]);
  return painted;
}

export function IssuePropertyGroups({
  documentArtifact,
  drawerBox,
  editingField,
  isClosed,
  issue,
  onEditingField,
  state,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  drawerBox: HTMLElement | null;
  editingField: IssueField | null;
  isClosed: boolean;
  issue: IssueDetails;
  onEditingField: (field: IssueField | null) => void;
  state: UserState | undefined;
  writes: IssueHeaderWrites;
}): ReactNode {
  const folds = usePropertyFolds(drawerBox);
  const painted = usePainted();
  const reading = useMarginDrawer()?.open === true && painted;
  const titlesSettled = useRelationTitlesSettled(issue, reading && folds.isOpen("where"));
  const parentControl = useRef<HTMLButtonElement>(null);
  const routeControl = useRef<HTMLButtonElement>(null);
  const leftEditor = useRef<IssueField | null>(null);
  const closeEditor = () => {
    leftEditor.current = editingField;
    onEditingField(null);
  };
  useEffect(() => {
    const left = leftEditor.current;
    leftEditor.current = null;
    if (left === null || editingField !== null || !focusOnDocument()) return;
    const parentRow = parentControl.current?.closest("[data-details-row]");
    const controls =
      left === "parent"
        ? [
            parentControl.current,
            parentRow?.querySelector<HTMLElement>("a[href]"),
            groupHeading("where"),
          ]
        : [routeControl.current, groupHeading("people")];
    firstUsable(...controls)?.focus();
  }, [editingField]);
  const line = `border-t pt-2 first:border-t-0 first:pt-0 ${pageLineBorder}`;
  return (
    <div className="flex min-w-0 flex-col gap-3" data-testid="issue-property-groups">
      <div className={line}>
        <PeopleGroup
          editingRoute={editingField === "route"}
          fold={folds.fold("people")}
          isClosed={isClosed}
          issue={issue}
          onCloseEditor={closeEditor}
          onEditRoute={() => onEditingField("route")}
          routeControl={routeControl}
          writes={writes}
        />
      </div>
      <div className={line}>
        <LabelsGroup
          fold={folds.fold("labels")}
          isClosed={isClosed}
          issue={issue}
          writes={writes}
        />
      </div>
      <div className={line}>
        <WhereItSitsGroup
          editingParent={editingField === "parent"}
          fold={folds.fold("where")}
          isClosed={isClosed}
          issue={issue}
          onCloseEditor={closeEditor}
          onEditParent={() => onEditingField("parent")}
          parentControl={parentControl}
          reading={reading && folds.isOpen("where")}
          writes={writes}
        />
      </div>
      <div className={line}>
        <ReviewGroup
          documentArtifact={documentArtifact}
          fold={folds.fold("review")}
          issue={issue}
          reading={reading && folds.isOpen("review")}
          settled={titlesSettled}
        />
      </div>
      <div className={line}>
        <CodeGroup
          fold={folds.fold("code")}
          isClosed={isClosed}
          issue={issue}
          reading={reading && folds.isOpen("code")}
        />
      </div>
      <div className={line}>
        <AboutGroup fold={folds.fold("about")} issue={issue} />
      </div>
      <div className={line}>
        <ReferencedByRow issueKey={issue.key} reading={reading} />
      </div>
      <div className={line}>
        <DetailsFocusedNode issue={issue} state={state} />
      </div>
      <div className={line}>
        <IssuePins
          dismissed={
            state === undefined ? undefined : (stateForIssue(state, issue.key).dismissed ?? [])
          }
          issueKey={issue.key}
        />
      </div>
      <div className={line}>
        <DetailsHistory issue={issue} state={state} />
      </div>
    </div>
  );
}
