import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import { primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { requestedDocument, useWaitingRequests } from "../../dashboard/useWaitingItems";
import { labelsControlName } from "../../issue/IssueLabels";
import {
  ISSUE_SIDEBAR_SELECTOR,
  type ReportRowRefusal,
  SidebarGroup,
  SidebarRefusals,
  useSidebarMount,
} from "../../issue/IssueSidebar";
import { stateForIssue } from "../../issue/pins";
import { RouteReachUnknownMarker, UnresponsiveRouteMarker } from "../../issue/RouteReach";
import { IssueSidebarGroups } from "../../issue/sidebar/IssueSidebarGroups";
import { useSidebarBlockedBy } from "../../issue/useIssueBlockedBy";
import { useKeymap } from "../../shell/keymap";
import { chipOfLostAction } from "../approval-chip-box";
import { DetailsFocusedNode, SidebarHistory } from "../details-more";
import { type FocusFallback, useFocusKeeper } from "../focus-keeper";
import { IssuePins } from "../IssuePins";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { firstUsableIn, usableControl } from "../usable-control";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

/** Where the focus goes when the reader's own press takes away its control: the first control
 *  the lost one's row or group still offers, else the first of the sidebar's own. The keeper
 *  checks the shared press permission before asking this fallback, so a live update or a late
 *  read leaves the focus on the body and scrolls nothing. */
const nearestControlInTheSidebar: FocusFallback = ({ lost, place, root }) =>
  firstUsableIn((place ?? lost).closest("[data-sidebar-row], [data-sidebar-group]")) ??
  firstUsableIn(root);

/** Where the sidebar's keeper puts the focus after the reader's own press takes away its control:
 *  first the document's approval chip, when the lost control was one of that chip's two actions
 *  or a control of the Request changes dialog it opened (`chipOfLostAction`). Then the nearest
 *  control (`nearestControlInTheSidebar`). The header keeps its own focus independently
 *  (`IssueHeader.tsx`). */
const SIDEBAR_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  chipOfLostAction,
  nearestControlInTheSidebar,
];

/** Where the sidebar's groups stand on the page, read from the box the page hands them. */
export interface SidebarPlace {
  /** The box the page draws the groups into, or null until it is mounted. */
  readonly box: HTMLElement | null;
  /** Takes a refusal a row of the groups holds, named by its row: the page keeps them, and its
   *  header says them under its state line while the page has folded the groups away
   *  (`IssueOutlinePage`, `useRowRefusals`). Null where nothing says them there. */
  readonly report: ReportRowRefusal | null;
}

/**
 * The issue's properties, in the sidebar both issue pages draw (`IssueSidebarGroups`, the
 * design's Part 2, 11.2): People, Labels, Where it sits, Review, Code and About, then the row
 * the reader is on with their pins, and the issue's History last. Nothing stands behind a
 * Details panel: the groups are always drawn, beside the body from 1280 px up, folded to one
 * line of their names under the header from 761 to 1279 px, and after the body at 760 px and
 * below (`IssueOutlinePage`).
 *
 * The groups are drawn once, into the box the page hands this slot (`SidebarPlace.box`), so a
 * move from one place to the next keeps every editor and every list the reader opened.
 *
 * Slots share no state, so this slot makes its own set of the issue's writes; the header's
 * writes reach the same keyed line of the issue (`useIssueHeaderWrites.ts`). It binds `l`, which
 * presses the labels' control in the sidebar's Labels group.
 *
 * It fills the shell's margin slot with the margin's own cards, the threads of an open document
 * and its composer (`IssueMarginCards`): the margin draws no panel of the page's own now that
 * the properties stand in the sidebar.
 */
interface ParentEditor {
  readonly onParentEditing: (open: boolean) => void;
  readonly parentEditing: boolean;
}

interface SidebarDisplay {
  readonly revealSidebar: () => void;
  readonly sidebarOpen: boolean;
}

export function SidebarSlot({
  issue,
  place,
  ...controls
}: SlotProps & ParentEditor & SidebarDisplay & { place: SidebarPlace }): ReactNode {
  return <SidebarContents host={place.box} issue={issue} report={place.report} {...controls} />;
}

/**
 * When `SidebarSlot` renders with the same issue and place, as on an address change,
 * `SidebarContents` skips that render. A change in what its own hooks read still renders it.
 */
const SidebarContents = memo(function SidebarContents({
  host,
  issue,
  onParentEditing,
  parentEditing,
  report,
  revealSidebar,
  sidebarOpen,
}: Pick<SlotProps, "issue"> & ParentEditor & SidebarDisplay & {
  readonly host: SidebarPlace["box"];
  readonly report: SidebarPlace["report"];
}): ReactNode {
  const state = useQuery(userStateQuery()).data;
  const groupsBox = useSidebarMount(host);
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  // The one editor open in a row of the sidebar - the parent's, the route's or the issues this
  // one waits on - which the rows' own controls and the header's "⋯" open. The blocked-by
  // editor's draft and its write are held here, so a fold of the sidebar keeps the list the
  // reader typed and the refusal that landed while it was away (`BlockedByControl`).
  const [routeEditing, setRouteEditing] = useState(false);
  const blockedBy = useSidebarBlockedBy(issue.key);
  // The document each approval request that waits on the reader is on (`requestedDocument`),
  // which the Review group's gated steps draw their own two actions for. A stale approval is no
  // request and moves no control. The read is Dashboard's own, under its own key, so the header,
  // which counts the same items, and this group share it (`useWaitingItems`).
  //
  // With no request waiting the list is left out, which is `main`'s own rule for this page: its
  // properties line drew the two actions for each requested document (`IssuePropertiesRow.tsx`,
  // `actionsOn={requested}`) and its Details drew them for the issue's primary document
  // wherever no request waited (`IssueMargin.tsx` on `main`, `actions={!approvalWaits}`). An
  // empty list drew them nowhere, so an approved Spec and an approved Verification offered no
  // Request changes at all, which today's page offers (the design's 11.2, Review; 9.4 row 2).
  const requested = useWaitingRequests(issue.key).map((item) =>
    requestedDocument(item.ask, issue)
  );
  const requestedOfTheReader = requested.length === 0 ? undefined : requested;
  // The keeper of the box the groups are drawn into: a ref of its own, since the page owns the
  // box and hands it over as it mounts.
  const box = useMemo(() => ({ current: host }), [host]);
  useFocusKeeper(box, SIDEBAR_FOCUS_FALLBACKS);
  useKeymap("issue", [
    {
      // The labels' control is in the sidebar's Labels group: the key presses it, as a reader
      // does. While a save of the labels is out the control is busy, `aria-disabled` and
      // refusing to open, so `l` acts only while the control takes a press (`usableControl`).
      // The press opens the labels' own popover, which takes the focus.
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: "Edit labels",
      run: () => labelsControl(issue.key, writes.labels.isPending, issue.labels ?? [])?.click(),
      when: () =>
        usableControl(labelsControl(issue.key, writes.labels.isPending, issue.labels ?? [])),
    },
  ]);
  const routeSaving =
    writes.updateIssue.isPending && writes.updateIssue.variables?.input.route !== undefined;
  const groups = (
    <NoTooltips>
      <SidebarRefusals.Provider value={report}>
        <IssueSidebarGroups
          after={
            <>
              <SidebarGroup ownHeading={false} title="The row you are on">
                <DetailsFocusedNode issue={issue} state={state} />
              </SidebarGroup>
              {/* The group's own heading is the one heading here: `IssuePins` draws the
                  section's heading, which the reader's focus lands on, so a group heading of
                  its own read "Your pins" and then "Pinned" under it (step 9's review, fix
                  22). The group is named all the same, for a screen reader that lists the
                  sidebar's groups (`SidebarGroup`'s `aria-label`). */}
              <SidebarGroup ownHeading={false} title="Your pins">
                <IssuePins
                  dismissed={
                    state === undefined
                      ? undefined
                      : (stateForIssue(state, issue.key).dismissed ?? [])
                  }
                  issueKey={issue.key}
                />
              </SidebarGroup>
              <SidebarGroup ownHeading={false} title="History">
                <SidebarHistory
                  issue={issue}
                  open={sidebarOpen}
                  reveal={revealSidebar}
                  state={state}
                />
              </SidebarGroup>
            </>
          }
          // Each gated step whose request waits on the reader carries its own Approve and
          // Request changes, as `main`'s new page drew them in its properties line
          // (`IssuePropertiesRow.tsx`, `actionsOn={requested}`): the steps stand in this group
          // now (the design's 11.2), and the list stands with them.
          approvalActionsOn={requestedOfTheReader}
          blockedBy={blockedBy}
          claim={{
            release: () => writes.releaseClaim.mutate(issue.key),
            releasing: writes.releaseClaim.isPending,
          }}
          collaboratorsAtAddress
          deferLinkDetails={!sidebarOpen}
          documentArtifact={primarySpec(issue)}
          drafts={writes.drafts}
          fieldSave={writes}
          isClosed={issue.closed_at !== null}
          issue={issue}
          labels={{
            save: (next) => writes.labels.mutateAsync({ issueKey: issue.key, labels: next }),
            saving: writes.labels.isPending,
          }}
          onParentEditing={onParentEditing}
          onRouteEditing={setRouteEditing}
          parentEditing={parentEditing}
          routeEditing={routeEditing}
          routeMarkers={
            routeSaving ? null : (
              <>
                <UnresponsiveRouteMarker issue={issue} showRoute />
                {issue.route !== null && issue.route_status === "unknown" ? (
                  <RouteReachUnknownMarker testId="issue-route-unknown" />
                ) : null}
              </>
            )
          }
          saving={writes.updateIssue.isPending}
        />
      </SidebarRefusals.Provider>
    </NoTooltips>
  );
  return createPortal(groups, groupsBox);
});

/** The labels' control in the sidebar, by the name it has for the issue as it is now
 *  (`labelsControlName`): "Add a label to" followed by the key while it has no label,
 *  "Edit labels" once it has one, and "Saving labels of" followed by the key
 *  while a save is out. */
function labelsControl(
  issueKey: string,
  saving: boolean,
  labels: readonly string[]
): HTMLElement | null {
  const name = labelsControlName(issueKey, {
    labels,
    saving,
    words: { ANSWER_LINES, CONTROL_LABELS },
  });
  const control = document.querySelector<HTMLElement>(
    `${ISSUE_SIDEBAR_SELECTOR} button[aria-label="${CSS.escape(name)}"]`
  );
  return control?.closest("[hidden]") == null ? control : null;
}
