import { type ReactNode, useEffect, useRef } from "react";

import type { Artifact, IssueDetails } from "../../../api/types";
import { LAYOUT_GROUP_MAX } from "../../../components/CappedGroup";
import { ARM_ON_PRESS, useFocusPlace } from "../../../components/focus-place";
import {
  DetailsErrorLine,
  type RetryHandOff,
  useRetryHandOff,
  useSaidFailure,
} from "../../issue-page/details-error";
import { PROPERTY_LABELS as SHARED_PROPERTY_LABELS } from "../../issue-page/property-labels";
import { firstUsableControlIn, firstUsableIn } from "../../issue-page/usable-control";
import type { IssueHeaderWrites } from "../../issue-page/useIssueHeaderWrites";
import { focusOnDocument } from "../../shell/roving";
import { HEADER_SCROLLS_QUERY } from "../../issue-page/identity-block";
import { useMediaQuery } from "../../shell/useDialog";
import { SendStoppedError } from "../../writes/keyed-write";
import type { DueDateControlFailure } from "../DueDateControl";
import { ISSUE_SIDEBAR_ATTRIBUTE, sidebarRowSelector } from "../IssueSidebar";
import type { RepoControlFailure } from "../RepoControl";
import { closedStoppedNote, routeFailureNote } from "../stopped-notes";
import type { SidebarBlockedBy } from "../useIssueBlockedBy";
import type { IssueDrafts } from "../useIssueDrafts";
import { AboutGroup } from "./AboutGroup";
import { CodeGroup } from "./CodeGroup";
import { PeopleGroup, type SidebarClaim } from "./PeopleGroup";
import { ReviewGroup } from "./ReviewGroup";
import { type SidebarLabels, SidebarLabelsGroup } from "./SidebarLabelsGroup";
import { WhereItSitsGroup } from "./WhereItSitsGroup";

/** What the sidebar reads of the page's one write of the issue's fields (`useIssueHeaderWrites`)
 *  to say a refusal of the parent or of the route at that field's row. */
export type IssueFieldSave = Pick<
  IssueHeaderWrites,
  "parentError" | "parentSaveFailed" | "updateIssue"
>;

/** A write that was never made, which a sidebar given no `fieldSave` reads: one shape, kept
 *  outside the component, so the hook that says a refusal sees no change from render to
 *  render. */
const NO_FIELD_SAVE = {
  error: null,
  isError: false,
  isPending: false,
  method: undefined,
  submittedAt: 0,
  variables: undefined,
} as const;

/** The places of the sidebar that answer a loss of their own focus, which the sidebar's own
 *  hand-off leaves alone (`noteSidebarFocus`): the Parent, Messages go to and Blocked by rows,
 *  whose editor hands the focus back to the row's control as the reader closes it and leaves it
 *  on the page's body where a closed issue draws no control (`IssueHeaderForms`'s
 *  `useSavedEditorHandOff`, `leftEditor` below); the Repository and Due date rows, whose Retry
 *  hands its focus to the row's own control once the write lands (`useRetryHandOff`); and the
 *  Review group, where the chip takes the focus of the approval it answers
 *  (`doc/ApprovalChip.tsx`). */
const ANSWERS_ITS_OWN_LOSS = [
  sidebarRowSelector(SHARED_PROPERTY_LABELS.parent),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.route),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.blocked_by),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.repository),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.due_date),
  '[data-testid="issue-review"]',
].join(", ");

/** The first control of the sidebar's row `label` that takes a press, where a Retry of that
 *  row hands its focus once its line goes (`useRetryHandOff`). */
function rowControl(label: string): () => HTMLElement | null {
  return () => firstUsableIn(document.querySelector(sidebarRowSelector(label))) ?? null;
}

/**
 * The issue page's sidebar, in the design's groups (Part 2, 11.2): every property that stood in
 * a Details panel, in named groups that always show, People first and About last
 * (`PeopleGroup`, `SidebarLabelsGroup`, `WhereItSitsGroup`, `ReviewGroup`, `CodeGroup`, `AboutGroup`).
 * Both issue pages draw this one sidebar - today's from its header (`IssueHeader.tsx`), the new
 * page from its own slot - so neither draws a second copy of a property or of the control that
 * writes it.
 *
 * The page places it (`IssuePage`): beside the body from 1280 px up, folded to one line of its
 * group names under the header from 761 to 1279 px (`SidebarFold`), and after the body at
 * 760 px and below. The groups it holds are drawn once, wherever that place is.
 *
 * The editors in it - the route's, the parent's - write through the drafts the page's header
 * holds (`drafts`), so a write made here and one made in the header keep their order in the
 * issue's one line of the keyed store. A write of one of those fields that Dispatch refuses is
 * said in the row it was saved from, with Dispatch's reason and a Retry (`fieldSave`, root R22):
 * a refusal is said where the reader acted. A page that passes no `fieldSave` leaves those rows
 * saying nothing of it.
 */
export function IssueSidebarGroups({
  after,
  approvalActionsOn,
  blockedBy,
  claim,
  collaboratorsAtAddress = false,
  deferLinkDetails = false,
  documentArtifact,
  drafts,
  fieldSave,
  isClosed,
  issue,
  labels,
  onParentEditing,
  onRouteEditing,
  parentEditing,
  routeEditing,
  routeMarkers,
  saving,
}: {
  /** The documents whose approval request waits on the reader, so each gated step the Review
   *  group draws for one of them carries its own Approve and Request changes (`ApprovalSteps`).
   *  A page that passes none - today's, which never drew them there - leaves each entry to the
   *  primary document's rule. */
  approvalActionsOn?: readonly string[];
  /** What the page draws after About: its own groups and any panel one of the rows opened. */
  after?: ReactNode;
  /** The Blocked by row's editor, which the page holds as it holds the parent's and the
   *  route's: the list typed into it, whether it is open, and the write that saves it
   *  (`useIssueBlockedBy`). A page that passes none draws the issues it waits on and no
   *  control. */
  blockedBy?: SidebarBlockedBy;
  claim: SidebarClaim;
  /** Whether the sidebar owns the list at `/collaborators`, rather than the page's own tab. */
  collaboratorsAtAddress?: boolean;
  deferLinkDetails?: boolean;
  /** The issue's primary document, whose approval the Review group draws. */
  documentArtifact: Artifact | undefined;
  drafts: IssueDrafts;
  /** The page's one write of the issue's fields (`useIssueHeaderWrites`), whose refusal of the
   *  parent or the route this sidebar says at that field's row. Left out by a page that says
   *  those refusals itself. */
  fieldSave?: IssueFieldSave;
  isClosed: boolean;
  issue: IssueDetails;
  labels: SidebarLabels;
  onParentEditing: (editing: boolean) => void;
  onRouteEditing: (editing: boolean) => void;
  /** Whether the parent's and the route's editors are open: the page holds them, so the
   *  header's "⋯" can open one in a sidebar the header does not own. */
  parentEditing: boolean;
  routeEditing: boolean;
  /** What the page says of the route's reach beside its value, where it says anything: the
   *  quiet markers of a holder that missed its heartbeats and of a reach Dispatch could not
   *  judge. The one marker for a route that reaches nobody stands in the header. */
  routeMarkers?: ReactNode;
  /** Whether a write of the issue's fields is out, which the controls that queue behind it
   *  read. */
  saving: boolean;
}): ReactNode {
  // Each list of the sidebar shows 10 entries, and 3 on a phone, then "+N" (the design's 11.2).
  const listMax = useMediaQuery(HEADER_SCROLLS_QUERY) ? 3 : LAYOUT_GROUP_MAX;
  // The refusal of the last write of the issue's fields, said at the row it was saved from: a
  // refusal is said where the reader acted (root R22). The route's line says Dispatch's reason,
  // or the page's own where Dispatch gave none, with a Retry that sends the draft again. It
  // stands while the draft still holds a route the issue does not: a reader who leaves the
  // editor puts the saved route back, and Retry would then send nothing. On a closed issue it
  // offers no Retry, since Dispatch refuses every route of a closed issue (`ISSUE_CLOSED`), and
  // says so. It stays while the save its Retry sent again is out (`useSaidFailure`), and the
  // row's control takes the focus Retry held once the route lands (`useRetryHandOff`).
  const fieldFailure = useSaidFailure(fieldSave?.updateIssue ?? NO_FIELD_SAVE);
  const routeStopped = fieldFailure?.error instanceof SendStoppedError;
  const routeFailureShown =
    fieldFailure !== null &&
    fieldFailure.variables?.input.route !== undefined &&
    drafts.route !== (issue.route ?? "");
  const routeRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.route));
  // The box an editor of a row holds the focus in goes with the editor, so leaving it - by a
  // save, by Cancel or by Escape - gives the focus back to the row's own control, not to the
  // page; only where the focus fell to the document, the one focus the page takes back for the
  // reader (`shell/roving.ts`). The parent's link, which the Parent row draws before that
  // control, is no control of the row (`firstUsableControlIn`). On a closed issue the row's
  // control takes no press, so the focus goes to that link where the issue has one, and where
  // the row holds nothing that takes the focus it stays on the page's body: the sidebar names
  // its groups with plain headings, which take none (the design's 11.2).
  const leftEditor = useRef<"parent" | "route" | null>(null);
  if (parentEditing) leftEditor.current = "parent";
  if (routeEditing) leftEditor.current = "route";
  useEffect(() => {
    const left = leftEditor.current;
    if (left === null || parentEditing || routeEditing) return;
    leftEditor.current = null;
    if (!focusOnDocument()) return;
    const row = document.querySelector(
      sidebarRowSelector(
        left === "parent" ? SHARED_PROPERTY_LABELS.parent : SHARED_PROPERTY_LABELS.route
      )
    );
    (firstUsableControlIn(row) ?? firstUsableIn(row))?.focus();
  }, [parentEditing, routeEditing]);
  // A repository or a due date Dispatch refused is said at its row in the page's own line, with
  // a Retry that sends the pick again, as the parent's and the route's refusals are (root R22),
  // and the focus the Retry held goes on to the row's own first control once the line goes: the
  // box while one is drawn, else the text the row draws in its place. A day Dispatch takes for
  // no day of the calendar (`DUE_DATE_INPUT`) the Due date row says in the sentence both issue
  // pages say it in, which its control hands on as its message (`issue/due-date-words.ts`),
  // with no Retry, which would send the same day to the same refusal; every other refusal in
  // Dispatch's words, with the control's Retry. On a closed issue there is no Retry - Dispatch
  // saves no repository and no due date of a closed issue (`ISSUE_CLOSED`) - and a pick the
  // reader stopped says the issue is closed instead.
  const repoRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.repository));
  const dueDateRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.due_date));
  const sayFieldFailure =
    (field: string, retry: RetryHandOff) =>
    (failure: DueDateControlFailure | RepoControlFailure): ReactNode => (
      <DetailsErrorLine
        message={
          closedStoppedNote(
            { isClosed, stopped: failure.stopped },
            `the ${field} of ${issue.key}`,
            field
          ) ?? failure.message
        }
        onRetry={isClosed ? undefined : failure.retry}
        {...retry}
      />
    );
  const sidebarBox = useRef<HTMLDivElement>(null);
  // The sidebar's own hand-off (#3729's `useFocusPlace`, which the header's Attention group held
  // before the design moved the claim and the labels in here): a press of the reader's that
  // takes its own control away - Release, once its release has landed and the claim has gone
  // with it - leaves the focus on the control now at that control's place, else on the nearest
  // one before it that the reader can see, rather than on the page's body. A place of the
  // sidebar that answers a loss of its own keeps it (`ANSWERS_ITS_OWN_LOSS`): the walk back
  // would otherwise take a focus those rules leave on the page's body, or hand on themselves,
  // to a control of another group.
  const noteSidebarFocus = useFocusPlace(
    (element) => (element.closest(ANSWERS_ITS_OWN_LOSS) === null ? sidebarBox.current : null),
    () => null
  );
  return (
    // As many columns of groups as the sidebar's place holds: one in a column, two or more where
    // it opens under the header, so it costs the body little height there.
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the sidebar took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside it (`armOnPress`), so the box needs no role of its own.
    <div
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(min(18rem,100%),1fr))] gap-x-8 gap-y-4"
      {...{ [ISSUE_SIDEBAR_ATTRIBUTE]: "" }}
      {...ARM_ON_PRESS}
      onFocus={noteSidebarFocus}
      ref={sidebarBox}
    >
      <PeopleGroup
        claim={claim}
        collaboratorsAtAddress={collaboratorsAtAddress}
        drafts={drafts}
        isClosed={isClosed}
        issue={issue}
        onRouteEditing={onRouteEditing}
        routeEditing={routeEditing}
        routeFailure={
          routeFailureShown ? (
            <DetailsErrorLine
              error={fieldFailure.error}
              failure={fieldFailure.count}
              message={routeFailureNote(fieldFailure.error, { isClosed, stopped: routeStopped })}
              onRetry={isClosed ? undefined : drafts.retry}
              refused={fieldSave?.updateIssue.isPending === true}
              {...routeRetry}
            />
          ) : null
        }
        routeMarkers={routeMarkers}
        saving={saving}
      />
      <SidebarLabelsGroup isClosed={isClosed} issue={issue} labels={labels} listMax={listMax} />
      <WhereItSitsGroup
        blockedBy={blockedBy}
        drafts={drafts}
        fieldSave={fieldSave}
        isClosed={isClosed}
        issue={issue}
        listMax={listMax}
        onParentEditing={onParentEditing}
        parentEditing={parentEditing}
        saving={saving}
        sayDueDateFailure={
          fieldSave === undefined ? undefined : sayFieldFailure("due date", dueDateRetry)
        }
      />
      <ReviewGroup
        approvalActionsOn={approvalActionsOn}
        documentArtifact={documentArtifact}
        issue={issue}
      />
      <CodeGroup
        deferLinkDetails={deferLinkDetails}
        isClosed={isClosed}
        issue={issue}
        listMax={listMax}
        saving={saving}
        sayRepoFailure={
          fieldSave === undefined ? undefined : sayFieldFailure("repository", repoRetry)
        }
      />
      <AboutGroup issue={issue} />
      {after}
    </div>
  );
}
