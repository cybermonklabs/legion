import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import { primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { requestedDocument, useWaitingItems } from "../../dashboard/useWaitingItems";
import { labelsControlName } from "../../issue/IssueLabels";
import { SidebarGroup, SidebarRefusals } from "../../issue/IssueSidebar";
import { IssueSidebarGroups } from "../../issue/IssueSidebarGroups";
import { stateForIssue } from "../../issue/pins";
import { RouteReachUnknownMarker, UnresponsiveRouteMarker } from "../../issue/RouteReach";
import { useIssueBlockedBy } from "../../issue/useIssueBlockedBy";
import { useMargin } from "../../margin/margin-context";
import { useKeymap } from "../../shell/keymap";
import { chipOfLostAction } from "../approval-chip-box";
import { DetailsFocusedNode, DetailsHistory } from "../details-more";
import { type FocusFallback, useFocusKeeper } from "../focus-keeper";
import { IssueMarginCards } from "../IssueMargin";
import { IssuePins } from "../IssuePins";
import { useFillMarginSlot } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { firstUsableControlIn, usableControl } from "../usable-control";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

/** The key `l`'s name in the list of keys. */
const LABELS_CONTROL_NAME = "Edit labels";

/** Where the sidebar's keeper puts the focus once a write takes away the control that held it:
 *  the document's approval chip, when the lost control was one of that chip's two actions or a
 *  control of the Request changes dialog it opened (`chipOfLostAction`). Both actions go as soon
 *  as the request is answered, here or by another reviewer, and the reader stays on the document
 *  they reviewed. The chip stands in this sidebar now (the design's 11.2), so the keeper is the
 *  sidebar's; the header keeps its own for the controls it still draws (`IssueHeader.tsx`). */
/** Where the focus goes when no nearer fallback holds it: the first control the lost one's own
 *  row or group still offers, else the first of the sidebar's own. A write that closes the issue
 *  disables the controls it refuses - the assignee, the repository, the due date - and a
 *  keyboard reader who ran it would otherwise be left on the page's body, from which the next
 *  Tab starts again at the top of the page (root R22; the header's keeper keeps its own focus
 *  the same way, `IssueHeader.tsx`). */
const nearestControlInTheSidebar: FocusFallback = ({ lost, place, root }) =>
  firstUsableControlIn((place ?? lost).closest("[data-sidebar-row], [data-sidebar-group]")) ??
  firstUsableControlIn(root);

const SIDEBAR_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  chipOfLostAction,
  nearestControlInTheSidebar,
];

/** Where the sidebar's groups stand on the page, read from the box the page hands them. */
export interface SidebarPlace {
  /** The box the page draws the groups into, or null until it is mounted. */
  readonly box: HTMLElement | null;
  /** Whether the page has folded the groups away, so a refusal one of their rows holds is said
   *  under the header's state line instead (`IssueHeader`). */
  readonly folded: boolean;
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
export function SidebarSlot({ issue, place }: SlotProps & { place: SidebarPlace }): ReactNode {
  const state = useQuery(userStateQuery()).data;
  // A portal remounts its children when its container changes. Keep one container, as
  // DocumentStage does for an editor, and move it between the page's sidebar boxes instead.
  // Otherwise crossing the fold's breakpoint resets History's visit mark and its open list.
  const [groupsBox] = useState(() => document.createElement("div"));
  useLayoutEffect(() => {
    place.box?.append(groupsBox);
    return () => groupsBox.remove();
  }, [groupsBox, place.box]);
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  // The one editor open in a row of the sidebar - the parent's, the route's or the issues this
  // one waits on - which the rows' own controls and the header's "⋯" open. The blocked-by
  // editor's draft and its write are held here, so a fold of the sidebar keeps the list the
  // reader typed and the refusal that landed while it was away (`BlockedByControl`).
  const [parentEditing, setParentEditing] = useState(false);
  const [routeEditing, setRouteEditing] = useState(false);
  const [blockedByEditing, setBlockedByEditing] = useState(false);
  const [blockedByDraft, setBlockedByDraft] = useState("");
  const blockedByWrite = useIssueBlockedBy(issue.key, () => setBlockedByEditing(false));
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
  const requested = useWaitingItems(issue.key).items.flatMap((item) =>
    item.kind === "approval" ? [requestedDocument(item.ask, issue)] : []
  );
  const requestedOfTheReader = requested.length === 0 ? undefined : requested;
  // The keeper of the box the groups are drawn into: a ref of its own, since the page owns the
  // box and hands it over as it mounts.
  const box = useMemo(() => ({ current: place.box }), [place.box]);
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
      label: LABELS_CONTROL_NAME,
      run: () => labelsControl(issue.key, writes.labels.isPending, issue.labels ?? [])?.click(),
      when: () =>
        usableControl(labelsControl(issue.key, writes.labels.isPending, issue.labels ?? [])),
    },
  ]);
  const routeSaving =
    writes.updateIssue.isPending && writes.updateIssue.variables?.input.route !== undefined;
  const groups = (
    <NoTooltips>
      <SidebarRefusals.Provider value={null}>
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
                <DetailsHistory issue={issue} state={state} />
              </SidebarGroup>
            </>
          }
          // Each gated step whose request waits on the reader carries its own Approve and
          // Request changes, as `main`'s new page drew them in its properties line
          // (`IssuePropertiesRow.tsx`, `actionsOn={requested}`): the steps stand in this group
          // now (the design's 11.2), and the list stands with them.
          approvalActionsOn={requestedOfTheReader}
          blockedBy={{
            draft: blockedByDraft,
            editing: blockedByEditing,
            onDraft: setBlockedByDraft,
            onEditing: setBlockedByEditing,
            write: blockedByWrite,
          }}
          claim={{
            release: () => writes.releaseClaim.mutate(issue.key),
            releasing: writes.releaseClaim.isPending,
          }}
          documentArtifact={primarySpec(issue)}
          drafts={writes.drafts}
          fieldSave={writes}
          isClosed={issue.closed_at !== null}
          issue={issue}
          labels={{
            save: (next) => writes.labels.mutateAsync({ issueKey: issue.key, labels: next }),
            saving: writes.labels.isPending,
          }}
          onParentEditing={setParentEditing}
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
  return (
    <>
      {createPortal(groups, groupsBox)}
      <MarginFill />
    </>
  );
}

/** The labels' control in the sidebar, by the name it has for the issue as it is now
 *  (`labelsControlName`): "Add a label to CORE-1" while it has no label, "Edit labels" once it
 *  has one, and "Saving labels of CORE-1" while a save of them is out. */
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
  return document.querySelector<HTMLElement>(
    `[data-issue-sidebar] button[aria-label="${CSS.escape(name)}"]`
  );
}

/**
 * The page's fill of the shell's margin slot: the margin's own cards, the threads of an open
 * document and its composer, which stand there while a document's editor is on the page
 * (`useMargin().documentBridge`, which `ProofDocument.tsx` sets). It reads the margin's context,
 * which changes with every hover, selection and placement of the margin, so it is a component of
 * its own and those changes draw it alone.
 */
function MarginFill(): null {
  const documentUp = useMargin().documentBridge !== undefined;
  const fill = useCallback(
    (conversation: ReactNode) => (
      <IssueMarginCards conversation={documentUp ? conversation : undefined} />
    ),
    [documentUp]
  );
  useFillMarginSlot(fill);
  return null;
}
