import { useQuery } from "@tanstack/react-query";
import {
  lazy,
  type ReactNode,
  Suspense,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { dsGhostControlStart } from "../../../components/design-controls";
import { heldPress } from "../../../components/held-press";
import { ClaimChip } from "../../../components/list/holder";
import { useTooltips } from "../../../components/tooltips";
import { dsGhostHoverOnHead } from "../../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { useFollowing } from "../../issue-page/slots/following";
import { buildIssuePath } from "../../refs/page-routes";
import { AssigneeControl } from "../AssigneeControl";
import { IssueRouteDetails } from "../IssueHeaderForms";
import { EmptyValue, SidebarGroup, SidebarRow } from "../IssueSidebar";
import { SHARED_PROPERTY_LABELS } from "../shared-page-words";
import type { IssueDrafts } from "../useIssueDrafts";

const IssueCollaboratorList = lazy(() =>
  import("../../issue-page/IssueCollaboratorList").then(({ IssueCollaboratorList }) => ({
    default: IssueCollaboratorList,
  }))
);

/** The claim on the issue, as the sidebar acts on it: whether its release is out, and the
 *  release itself, which each page makes as its own write. */
export interface SidebarClaim {
  readonly releasing: boolean;
  readonly release: () => void;
}

/**
 * The People group's Collaborators (the design's Part 2, 11.2): one control that reads who
 * worked the issue only when it is pressed, through today's Collaborators route, so the page
 * reads nothing more on load; while that read is out it says so beside the control; then the
 * control is the count, and a press of it opens the list in the row ("Collaborators: a count,
 * and the list one press away"; 11.3 lists the collaborators under "their count"); and, where
 * the read failed, what failed with its Retry.
 *
 * It is one control through all of those states, never a control replaced by another: the focus
 * a key or an address put on it stays there as the read lands and the list opens (`t o` and
 * `/collaborators`, `details-more.tsx`), where a second element in its place would drop that
 * focus to the page's body.
 *
 * Where this row owns the issue's `/collaborators` address (`openAtAddress`), that address
 * reads the count and owes the list an opening, which the row applies in the commit the count
 * lands in. A reader or host close of this following's sidebar fold withdraws an opening still
 * owed, whether it comes before the row mounts or while the read is out: the answer then leaves
 * the list shut inside the closed fold, reopening the fold does not revive it, and one press of
 * the control opens it. A press while the opening is owed withdraws it too, as a press of the
 * list the address opened closes it. A close once the list has opened, or once the reader shut
 * it, changes nothing, and a fresh following owes a fresh opening. An expired focus grant alone
 * withdraws nothing, so the list still expands inside a closed fold. The legacy page owns its
 * list in a tab instead, so its sidebar opens a list only when the reader presses the control.
 *
 * It lives here, and not in `IssueSidebar.tsx` beside the group and the row, because it draws
 * `IssueCollaboratorList` of the new page's own modules: a browser row that reads the sidebar's
 * group names imports `IssueSidebar.tsx`, and that module must pull in no page module of its
 * own.
 */
function CollaboratorsValue({
  issueKey,
  openAtAddress,
}: {
  issueKey: string;
  openAtAddress: boolean;
}): ReactNode {
  const [asked, setAsked] = useState(false);
  const [open, setOpen] = useState(false);
  // The address's opening while it waits for the count, which the answer applies.
  const [owed, setOwed] = useState(false);
  const listId = useId();
  const countControl = useRef<HTMLButtonElement>(null);
  const { pathname } = useLocation();
  const following = useFollowing();
  const addressedFollowing =
    openAtAddress && pathname === buildIssuePath({ key: issueKey, kind: "collaborators" })
      ? following
      : undefined;
  useEffect(() => {
    if (addressedFollowing === undefined) return;
    setAsked(true);
    setOwed(true);
  }, [addressedFollowing]);
  const query = useQuery({ ...issueCollaboratorsQuery(issueKey), enabled: asked });
  const counted = asked && query.isSuccess;
  // The owed opening applies in the commit the count lands in, so no frame paints the list shut.
  useLayoutEffect(() => {
    if (!owed || !counted) return;
    setOwed(false);
    setOpen(true);
  }, [counted, owed]);
  const people = counted ? (query.data.people ?? []) : [];
  const count = counted ? people.length + (query.data.agents ?? []).length : undefined;
  return (
    <>
      {/* Counted, the control's words are the number, and its name says what the number counts,
          so a voice reader who says what it reads presses it (WCAG 2.5.3). The one control
          stands through every state - not asked, reading, failed, counted - so a key's focus
          stays on it, and it says it is busy while the read is out rather than going and
          dropping that focus to the page. */}
      <button
        aria-busy={asked && query.isPending}
        aria-controls={listId}
        aria-expanded={counted ? open : false}
        aria-label={
          count === undefined ? undefined : `${SHARED_PROPERTY_LABELS.collaborators} ${count}`
        }
        className={`ds-control -ml-2 inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${counted ? `${linkText} ${linkHoverText}` : `${textSecondaryOnSurface} ${dsGhostHoverOnHead}`} ${focusVisibleRing}`}
        data-sidebar-collaborators=""
        onClick={() => {
          // A press while the address's opening is owed withdraws it, as a press of the list the
          // address opened closes it.
          if (owed) {
            setOwed(false);
            setOpen(false);
            return;
          }
          if (!asked) {
            setAsked(true);
            setOpen(true);
            return;
          }
          setOpen((shown) => !shown);
        }}
        ref={countControl}
        type="button"
      >
        {count ?? "Count them"}
      </button>
      {asked && query.isPending ? <EmptyValue>Loading…</EmptyValue> : null}
      {asked && query.isError ? (
        <>
          <span className={dangerText}>Could not load the collaborators.</span>
          <button
            className={`ds-control inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
            onClick={() => void query.refetch()}
            type="button"
          >
            Retry
          </button>
        </>
      ) : null}
      {people.map((person) => (
        <span className={textSecondaryOnSurface} key={person.login}>
          {person.login}
        </span>
      ))}
      {counted && open ? (
        <div className="basis-full" id={listId}>
          <Suspense fallback={<EmptyValue>Loading…</EmptyValue>}>
            <IssueCollaboratorList issueKey={issueKey} owner={countControl} />
          </Suspense>
        </div>
      ) : null}
    </>
  );
}

/**
 * The sidebar's People group (the design's Part 2, 11.2): the assignee, who holds the claim
 * with its Release, where a person's messages go, and the collaborators.
 */
export function PeopleGroup({
  claim,
  collaboratorsAtAddress,
  drafts,
  isClosed,
  issue,
  onRouteEditing,
  routeEditing,
  routeFailure,
  routeMarkers,
  saving,
}: {
  claim: SidebarClaim;
  /** Whether the sidebar owns the list at `/collaborators`, rather than the page's own tab. */
  collaboratorsAtAddress: boolean;
  drafts: IssueDrafts;
  isClosed: boolean;
  issue: IssueDetails;
  onRouteEditing: (editing: boolean) => void;
  routeEditing: boolean;
  /** The line that says a refused route write, with its Retry, where the page says it here. */
  routeFailure: ReactNode;
  /** What the page says of the route's reach beside its value (`IssueSidebarGroups`). */
  routeMarkers: ReactNode;
  saving: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <SidebarGroup title="People">
      <SidebarRow label={SHARED_PROPERTY_LABELS.assignee}>
        {/* The person as the design draws one - a round avatar with their initial, then their
            name - rather than a filled chip with neither (the design's Part 3, 15.2, Person,
            and Part 5, 21.2 rules 5 and 7; the triage's item 31). */}
        <AssigneeControl
          assignee={issue.assignee}
          disabled={isClosed}
          issueKey={issue.key}
          variant="row"
        />
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.claim}>
        {issue.claim === null ? (
          <EmptyValue>No one</EmptyValue>
        ) : (
          <>
            {/* `inRow`: the row draws the label, so the chip does not draw "Claimed by" again
                (the design's 11.2, a field is "its 12 px label, then its value"), and its
                words wrap rather than being cut. */}
            <ClaimChip claim={issue.claim} inRow liveness={issue} />
            {/* The name says what the tooltip said, so the control says it where the page
                carries no tooltip: no element of the new issue page does (root R6). Today's
                page keeps the tooltip, which R6 does not bind. The name begins with the word
                on the button, so a voice reader who says what it reads presses it (WCAG
                2.5.3). */}
            <button
              aria-label={`Release the claim on ${issue.key} so another agent can take the issue`}
              className={dsGhostControlStart}
              // Held, not disabled, while its release is out: the pressed Release keeps the
              // keyboard focus, and a second press sends nothing. Once the release lands, the
              // claim goes and Release with it, and the sidebar's hand-off
              // (`noteSidebarFocus`) sends the focus on.
              {...heldPress(claim.releasing, claim.release)}
              title={
                tooltips ? "Release this claim so another agent can take the issue" : undefined
              }
              type="button"
            >
              {claim.releasing ? "Releasing…" : "Release"}
            </button>
          </>
        )}
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.route}>
        <IssueRouteDetails
          drafts={drafts}
          editing={routeEditing}
          isClosed={isClosed}
          onCancel={() => {
            drafts.discardRoute();
            onRouteEditing(false);
          }}
          onEditingChange={onRouteEditing}
          saving={saving}
        />
        {routeMarkers}
        {/* Where a person's answers, comments and messages go beside the route (the design's
            11.2, People): the agent holding the claim gets its own copy, and with neither a
            route nor a claim a person's comment goes to the agents that wrote the spec (step
            9's review, fix 10). The row said the route alone, so a reader with no route read
            nothing of where their words went. */}
        {issue.claim === null ? (
          (issue.route ?? "") === "" ? (
            <p className={`w-full text-xs ${textMutedOnSurface}`} data-route-goes="none">
              With no route and no claim, a comment goes to the agents that wrote the spec.
            </p>
          ) : null
        ) : (
          <p className={`w-full text-xs ${textMutedOnSurface}`} data-route-goes="claim">
            The agent that holds the claim gets its own copy.
          </p>
        )}
        {routeFailure}
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.collaborators}>
        <CollaboratorsValue issueKey={issue.key} openAtAddress={collaboratorsAtAddress} />
      </SidebarRow>
    </SidebarGroup>
  );
}
