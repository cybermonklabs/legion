import type { Artifact, IssueDetails, UserState } from "@legion/contracts";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { focusOnDocument } from "../../../lib/roving";
import { pageLineBorder } from "../../../theme/shell-classes";
import { stateForIssue } from "../../issue/pins";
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
import { hasReview, ReviewGroup } from "./ReviewGroup";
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
  specVersion,
  state,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  drawerBox: HTMLElement | null;
  editingField: IssueField | null;
  isClosed: boolean;
  issue: IssueDetails;
  onEditingField: (field: IssueField | null) => void;
  specVersion?: number | undefined;
  state: UserState | undefined;
  writes: IssueHeaderWrites;
}): ReactNode {
  const folds = usePropertyFolds(drawerBox);
  const painted = usePainted();
  const reading = useMarginDrawer()?.open === true && painted;
  const where = useRef<HTMLDivElement>(null);
  const titlesSettled = useRelationTitlesSettled(issue, reading && folds.isOpen("where"), where);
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
      <div className={line} ref={where}>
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
      {hasReview(documentArtifact, issue) ? (
        <div className={line}>
          <ReviewGroup
            documentArtifact={documentArtifact}
            fold={folds.fold("review")}
            issue={issue}
            reading={reading && folds.isOpen("review")}
            settled={titlesSettled}
            specVersion={specVersion}
          />
        </div>
      ) : null}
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
