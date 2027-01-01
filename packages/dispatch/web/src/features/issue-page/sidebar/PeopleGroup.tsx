import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { type ReactNode, type RefObject, useRef } from "react";

import { apiErrorMessage } from "../../../api/client";
import type { IssueDetails } from "../../../api/types";
import { pageMutedText, pressClearance, pressClearanceAround } from "../../../theme/shell-classes";
import { AssigneeControl } from "../../issue/AssigneeControl";
import { UnreachableRouteMarker } from "../../issue/RouteReach";
import { SendStoppedError, stoppedWriteNote } from "../../writes/keyed-write";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "../details-error";
import { detailsEditor } from "../details-rows";
import { IssueClaimControl } from "../IssueClaimControl";
import { IssueFieldForms } from "../IssueFieldForms";
import { IssueRouteControl } from "../IssueRouteControl";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, STATE_LINES } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { firstUsable } from "../usable-control";
import type { IssueHeaderWrites } from "../useIssueHeaderWrites";
import { closedStoppedNote, GROUP_TITLES, groupHeading, groupId, rowMarks } from "./group-parts";
import { PeopleLists } from "./people-lists";
import { OpensDetailsAt } from "./refusal-opens";

export function PeopleGroup({
  editingRoute,
  fold,
  isClosed,
  issue,
  onCloseEditor,
  onEditRoute,
  routeControl,
  writes,
}: {
  editingRoute: boolean;
  fold: PropertyGroupFold;
  isClosed: boolean;
  issue: IssueDetails;
  onCloseEditor: () => void;
  onEditRoute: () => void;
  routeControl: RefObject<HTMLButtonElement | null>;
  writes: IssueHeaderWrites;
}): ReactNode {
  const routeValue = useRef<HTMLDivElement>(null);
  const fieldFailure = useSaidFailure(writes.fieldWrites.route);
  const routeStopped = fieldFailure?.error instanceof SendStoppedError;
  const routeFailureShown =
    fieldFailure !== null &&
    fieldFailure.variables?.input.route !== undefined &&
    writes.drafts.route !== (issue.route ?? "");
  const routeRetry = useRetryHandOff(() =>
    routeFailureShown
      ? null
      : firstUsable(
          routeControl.current,
          routeValue.current?.querySelector<HTMLElement>("input"),
          groupHeading("people")
        )
  );
  return (
    <PropertyGroup fold={fold} id={groupId("people")} title={GROUP_TITLES.people}>
      <Property
        label={PROPERTY_LABELS.assignee}
        marks={rowMarks(PROPERTY_LABELS.assignee, "assignee")}
      >
        <AssigneeControl
          assignee={issue.assignee}
          disabled={isClosed}
          issueKey={issue.key}
          variant="header"
        />
      </Property>
      <Property label={PROPERTY_LABELS.claim} marks={rowMarks(PROPERTY_LABELS.claim, "claim")}>
        <div
          className={`flex min-w-0 flex-col items-start gap-1 ${pressClearance} ${pressClearanceAround}`}
        >
          <IssueClaimControl issue={issue} writes={writes} />
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.route} marks={rowMarks(PROPERTY_LABELS.route, "route")}>
        <div
          className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance} ${pressClearanceAround}`}
          ref={routeValue}
        >
          <IssueRouteControl
            controlRef={routeControl}
            editing={editingRoute}
            isClosed={isClosed}
            issue={issue}
            onEdit={onEditRoute}
            writes={writes}
          />
          {writes.drafts.route === (issue.route ?? "") ? (
            <UnreachableRouteMarker issue={issue} showRoute />
          ) : null}
          {issue.claim === null ? (
            (issue.route ?? "") === "" ? (
              <p
                className={`w-full text-xs ${pageMutedText}`}
                data-route-goes="none"
                {...pageChrome}
              >
                {STATE_LINES.route_goes_to_spec}
              </p>
            ) : null
          ) : (
            <p
              className={`w-full text-xs ${pageMutedText}`}
              data-route-goes="claim"
              {...pageChrome}
            >
              {STATE_LINES.route_claim_copy}
            </p>
          )}
          {editingRoute ? (
            <div className="contents" {...detailsEditor}>
              <IssueFieldForms
                field="route"
                isClosed={isClosed}
                issue={issue}
                onClose={onCloseEditor}
                writes={writes}
              />
            </div>
          ) : null}
          {routeFailureShown ? <OpensDetailsAt row="route" /> : null}
          {routeFailureShown ? (
            <DetailsErrorLine
              error={fieldFailure.error}
              failure={fieldFailure.count}
              message={
                closedStoppedNote(
                  { isClosed, stopped: routeStopped },
                  "this change to the issue",
                  "route"
                ) ??
                (routeStopped
                  ? stoppedWriteNote("this change to the issue", "saved", {
                      anew: "Retry sends what the field holds now as a new write.",
                    })
                  : apiErrorMessage(fieldFailure.error, "Could not update this issue."))
              }
              onRetry={isClosed ? undefined : writes.drafts.requestRouteSubmit}
              refused={writes.updateIssue.isPending ? ANSWER_LINES.saving_field : undefined}
              {...routeRetry}
            />
          ) : null}
        </div>
      </Property>
      <PeopleLists issue={issue} />
    </PropertyGroup>
  );
}
