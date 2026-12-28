import { type QueryClient, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefCallback, useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { api, apiErrorMessage } from "../../api/client";
import { type ReferenceTargetsAnswer, referenceTargetsQuery } from "../../api/queries";
import type { Artifact, IssueDetails, UserState } from "../../api/types";
import { PriorityDetails } from "../../components/list/priority";
import { StatusDetails, StatusGlyph } from "../../components/list/status";
import { pageAvatar, pageFailedText, pageHeaderControl, pageRowHoverBg } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { useWaitingRequests } from "../dashboard/useWaitingItems";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { DueDateControl, type DueDateControlFailure } from "../issue/DueDateControl";
import { GitHubLink } from "../issue/GitHubLink";
import { gatedStepEntries, STEP_LABELS } from "../issue/gated-steps";
import {
  COMPONENT_CHIP,
  componentChipIds,
  IssueComponentsLine,
} from "../issue/IssueComponentsLine";
import { IssueLabels } from "../issue/IssueLabels";
import { issuePriority } from "../issue/issue-priority";
import { stateForIssue } from "../issue/pins";
import { RepoControl, type RepoControlFailure } from "../issue/RepoControl";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { listedEdges, ReferencedBy } from "../refs/ReferencedBy";
import { EVENT_FRESH, referencesQuery, standsFailed } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { focusOnDocument } from "../shell/roving";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { BlockedByControl } from "./BlockedByControl";
import {
  DetailsErrorLine,
  retryRead,
  useRetryHandOff,
  useSaidFailure,
  useTitlesRetry,
} from "./details-error";
import {
  CALENDAR_PAGE,
  CIRCLED_DOT,
  FLAG,
  GRID_SQUARE,
  HOUSE,
  LINED_SQUARE,
  RIGHT_OVER_LEFT_ARROWS,
  SMILING_FACE,
  SQUARE_IN_SQUARE,
  TICKED_BOX,
  UPRIGHT_BAR,
} from "./details-icons";
import {
  IssueList,
  PropertySection,
  Row,
  SMALL_GLYPH,
  STATUS_ROW_SHAPE,
  useListPages,
} from "./details-leaves";
import { DetailsFocusedNode, DetailsHistory, DetailsPeople } from "./details-more";
import { blockedByControlName, referencedByControlName } from "./details-names";
import { detailsEditor, detailsOpener } from "./details-rows";
import { IssueAddMenu } from "./IssueAddMenu";
import { IssueClaimControl } from "./IssueClaimControl";
import { type IssueField, IssueFieldForms } from "./IssueFieldForms";
import { IssuePins } from "./IssuePins";
import { IssueRouteControl } from "./IssueRouteControl";
import { useMarginDrawer, useMarginDrawsSlot } from "./margin-slot";
import { NoTooltips, PAGE_WORDS } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  DUE_DATE_REFUSALS,
  FILE_WORDS,
  PROGRESS_NOUNS,
  STATE_LINES,
} from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { ROW_LINK } from "./row-references";
import { firstUsable } from "./usable-control";
import { useIssueBlockedBy } from "./useIssueBlockedBy";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useMarginSections } from "./useMarginSections";
import { usePriorityHandOffs } from "./usePriorityHandOffs";

export const PARENT_ERROR_ID = "issue-parent-error";

/** The `legion_label_by` an issue read serves where the issue carries the `legion` label and
 *  Dispatch does not know which event added it (null means the issue carries no such label). */
export const LEGION_LABEL_BY_UNKNOWN = "unknown";

function legionLabelLine(
  issue: Pick<IssueDetails, "status" | "labels" | "status_seq" | "legion_label_by">,
): string | null {
  if (issue.legion_label_by === LEGION_LABEL_BY_UNKNOWN) {
    return STATE_LINES.legion_label_unknown;
  }
  const labelled = (issue.labels ?? []).some((label) => label.toLowerCase() === "legion");
  if (
    issue.status === "triage" &&
    labelled &&
    issue.legion_label_by === "user" &&
    issue.status_seq === null
  ) {
    return STATE_LINES.legion_status_move_unknown;
  }
  return null;
}

function LegionLabelLine({ issue }: { readonly issue: IssueDetails }) {
  const line = legionLabelLine(issue);
  return line === null ? null : (
    <p className={`basis-full text-xs ${pageQuietText}`} data-legion-label-unknown="">
      {line}
    </p>
  );
}

function closedStoppedNote(
  write: { readonly isClosed: boolean; readonly stopped: boolean },
  what: string,
  field: string
): string | undefined {
  return write.isClosed && write.stopped
    ? stoppedWriteNote(what, "saved", {
        anew: `The issue is closed, so the ${field} cannot be saved again.`,
      })
    : undefined;
}

export const TITLES_READ_FAILED = "Could not read the titles of these issues.";

function issueTitleIn(read: ReferenceTargetsAnswer | undefined, key: string): string | undefined {
  const reference = buildDispatchReference({ key, kind: "issue" });
  return read?.targets?.find((target) => target.ref === reference)?.name;
}

function keptUntilFailed(queryClient: QueryClient, queryKey: QueryKey) {
  return <T,>(before: T | undefined): T | undefined =>
    (queryClient.getQueryState(queryKey)?.errorUpdateCount ?? 0) > 0 ? undefined : before;
}

export function IssueMarginCards({
  conversation,
  panelHost,
}: {
  conversation?: ReactNode;
  panelHost: RefCallback<HTMLElement>;
}): ReactNode {
  const drawsPanel = useMarginDrawsSlot();
  return (
    <NoTooltips>
      <div
        className={drawsPanel ? "flex min-w-0 flex-col gap-3" : "contents"}
        data-testid={drawsPanel ? "issue-margin" : undefined}
        ref={drawsPanel ? panelHost : undefined}
      >
        {}
        <div className="contents" {...authorText}>
          {conversation}
        </div>
      </div>
    </NoTooltips>
  );
}

export function IssueMarginPanel({
  documentArtifact,
  drawerBox = null,
  editingField,
  isClosed,
  issue,
  onEditingField,
  state,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  drawerBox?: HTMLElement | null;
  editingField: IssueField | null;
  isClosed: boolean;
  issue: IssueDetails;
  onEditingField: (field: IssueField | null) => void;
  state: UserState | undefined;
  writes: IssueHeaderWrites;
}): ReactNode {
  const sections = useMarginSections();
  const [referencesOpen, setReferencesOpen] = useState(false);
  const pullRequestPages = useListPages<HTMLDivElement>();
  const linkPages = useListPages<HTMLDivElement>();
  const componentPages = useListPages<HTMLDivElement>();
  const referencePages = useListPages();
  const filePages = useListPages<HTMLUListElement>();
  const panel = useRef<HTMLDivElement>(null);
  const referencesPanelId = useId();
  const [blockedByEditing, setBlockedByEditing] = useState(false);
  const [blockedByDraft, setBlockedByDraft] = useState("");
  const blockedByWrite = useIssueBlockedBy(issue.key, () => setBlockedByEditing(false));
  const parentControl = useRef<HTMLButtonElement>(null);
  const parentValue = useRef<HTMLDivElement>(null);
  const routeControl = useRef<HTMLButtonElement>(null);
  const routeValue = useRef<HTMLDivElement>(null);
  const developmentHeading = useRef<HTMLButtonElement>(null);
  const leftEditor = useRef<IssueField | null>(null);
  const closeEditor = () => {
    leftEditor.current = editingField;
    onEditingField(null);
  };
  useEffect(() => {
    const left = leftEditor.current;
    leftEditor.current = null;
    if (left === null || editingField !== null || !focusOnDocument()) return;
    const rowControls =
      left === "parent"
        ? [parentControl.current, parentValue.current?.querySelector<HTMLElement>("a[href]")]
        : [routeControl.current];
    firstUsable(...rowControls, developmentHeading.current)?.focus();
  }, [editingField]);
  const fieldFailure = useSaidFailure(writes.updateIssue);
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
          developmentHeading.current
        )
  );
  const issueReference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const reading = useMarginDrawer()?.open === true;
  const readingDevelopment = reading && sections.isOpen("development");
  const readingReferences = reading && sections.isOpen("references");
  const blockers = issue.blocked_by ?? [];
  const queryClient = useQueryClient();
  const blockerRead = referenceTargetsQuery(
    blockers.map((key) => buildDispatchReference({ key, kind: "issue" }))
  );
  const blockerTitles = useQuery({
    ...blockerRead,
    ...EVENT_FRESH,
    enabled: readingDevelopment && blockers.length > 0,
    placeholderData: keptUntilFailed(queryClient, blockerRead.queryKey),
  });
  const titleOf = (key: string) => issueTitleIn(blockerTitles.data, key);
  const blocking = useQuery({
    enabled: readingDevelopment,
    queryFn: () => api.getReferences(issueReference, { kind: "blocked_by" }),
    queryKey: ["references", "to", issueReference, "blocked_by"],
    ...EVENT_FRESH,
  });
  const waiting = (blocking.data?.edges ?? []).flatMap((edge) =>
    edge.kind !== "blocked_by" || edge.node.issue_key === undefined ? [] : [edge.node.issue_key]
  );
  const referencesRead = useQuery({ ...referencesQuery(issueReference), enabled: false });
  const referencesListed = listedEdges(referencesRead.data?.edges, issueReference, true)?.length;
  const waitingRead = referenceTargetsQuery(
    waiting.map((key) => buildDispatchReference({ key, kind: "issue" }))
  );
  const waitingTitles = useQuery({
    ...waitingRead,
    ...EVENT_FRESH,
    enabled: readingDevelopment && waiting.length > 0,
    placeholderData: keptUntilFailed(queryClient, waitingRead.queryKey),
  });
  const blocks = waiting.map((key) => ({ key, title: issueTitleIn(waitingTitles.data, key) }));
  const blockedByValue = useRef<HTMLDivElement>(null);
  const titlesRetry = useTitlesRetry(blockerTitles, blockerRead.queryKey, () =>
    firstUsable(
      blockedByValue.current?.querySelector<HTMLElement>(
        `[aria-label="${CSS.escape(blockedByControlName(issue.key, blockers.length))}"]`
      ),
      blockedByValue.current?.querySelector<HTMLElement>("a[href]")
    )
  );
  const blocksValue = useRef<HTMLDivElement>(null);
  const blocksNone = useRef<HTMLSpanElement>(null);
  const firstWaiting = () => blocksValue.current?.querySelector<HTMLElement>("a[href]");
  const blockingRetry = useRetryHandOff(() => firstWaiting() ?? blocksNone.current);
  const waitingRetry = useTitlesRetry(waitingTitles, waitingRead.queryKey, firstWaiting);
  const priority = usePriorityHandOffs(issue, developmentHeading);
  const repoValue = useRef<HTMLDivElement>(null);
  const repoControlLeft = () =>
    firstUsable(
      repoValue.current?.querySelector<HTMLElement>("input"),
      ...(repoValue.current?.querySelectorAll<HTMLElement>("button") ?? []),
      developmentHeading.current
    );
  const repoWriteRetry = useRetryHandOff(repoControlLeft);
  const repoWhat = `the repository of ${issue.key}`;
  const sayRepoFailure = (failure: RepoControlFailure): ReactNode => (
    <DetailsErrorLine
      message={
        closedStoppedNote({ isClosed, stopped: failure.stopped }, repoWhat, "repository") ??
        failure.message
      }
      onRetry={isClosed ? undefined : failure.retry}
      {...repoWriteRetry}
    />
  );
  const dueDateValue = useRef<HTMLDivElement>(null);
  const dueDateWriteRetry = useRetryHandOff(() =>
    firstUsable(
      dueDateValue.current?.querySelector<HTMLElement>("input"),
      ...(dueDateValue.current?.querySelectorAll<HTMLElement>("button") ?? []),
      developmentHeading.current
    )
  );
  const sayDueDateFailure = (failure: DueDateControlFailure): ReactNode => (
    <DetailsErrorLine
      message={
        failure.words === undefined
          ? (closedStoppedNote(
              { isClosed, stopped: failure.stopped },
              `the due date of ${issue.key}`,
              "due date"
            ) ?? failure.message)
          : DUE_DATE_REFUSALS[failure.words]
      }
      onRetry={isClosed ? undefined : failure.retry}
      {...dueDateWriteRetry}
    />
  );
  const referencesValue = useRef<HTMLDivElement>(null);
  const referencesControl = useRef<HTMLButtonElement>(null);
  const referencesHeading = useRef<HTMLButtonElement>(null);
  const referencesRetry = useRetryHandOff(() =>
    firstUsable(
      referencesValue.current?.querySelector<HTMLElement>("a[href]"),
      referencesControl.current,
      referencesHeading.current
    )
  );
  const approvalWaits = useWaitingRequests(issue.key).length > 0;
  const status = writes.pendingStatus ?? issue.status;
  const gated = gatedStepEntries(issue);
  const approvalEntries = gated.some(
    (entry) => entry.step === "spec" || entry.document?.id === issue.primary_artifact_id
  )
    ? gated
    : [{ document: documentArtifact, label: STEP_LABELS.spec, step: "spec" as const }, ...gated];
  const pullRequests = (issue.external_links ?? []).filter((link) => link.kind === "github_pr");
  const otherLinks = (issue.external_links ?? []).filter((link) => link.kind !== "github_pr");
  const labels = issue.labels ?? [];
  const advances = issue.advances ?? [];
  const artifacts = issue.artifacts ?? [];
  const componentChips = componentChipIds(issue.components).length;
  const worksAt = issuePriority(issue);
  const none = (
    <span className={pageQuietText} {...pageChrome}>
      {CONTROL_LABELS.none}
    </span>
  );

  return (
    <div className="flex min-w-0 flex-col gap-3" ref={panel}>
      <PropertySection
        drawerBox={drawerBox}
        headingRef={developmentHeading}
        name="development"
        sections={sections}
      >
        <Row glyph={<StatusGlyph glyph={STATUS_ROW_SHAPE} />} label={PROPERTY_LABELS.status}>
          <StatusDetails status={status} words={PAGE_WORDS} />
        </Row>
        {}
        <Row glyph={UPRIGHT_BAR} label={PROPERTY_LABELS.priority}>
          {worksAt.level === null ? (
            none
          ) : (
            <PriorityDetails priority={worksAt} words={PAGE_WORDS} />
          )}
        </Row>
        <Row glyph="●" label={PROPERTY_LABELS.assignee}>
          {issue.assignee === null ? (
            none
          ) : (
            <span className="inline-flex min-w-0 items-center gap-1.5" {...authorText}>
              <span
                aria-hidden="true"
                className={`inline-grid size-5 shrink-0 place-items-center rounded-full text-xs leading-5 font-semibold before:content-[attr(data-initial)] ${pageAvatar}`}
                data-initial={issue.assignee.charAt(0).toUpperCase()}
              />
              <span className="min-w-0 [overflow-wrap:anywhere]">{issue.assignee}</span>
            </span>
          )}
        </Row>
        {}
        <Row glyph="#" label={PROPERTY_LABELS.labels} row="labels">
          {labels.length === 0 ? none : null}
          <IssueLabels
            chip="details"
            disabled={isClosed}
            externalLinks={issue.external_links ?? []}
            issueKey={issue.key}
            labels={labels}
            onSave={(next) => writes.labels.mutateAsync({ issueKey: issue.key, labels: next })}
            project={issue.project}
            saving={writes.labels.isPending}
            variant="rail"
          />
          <LegionLabelLine issue={issue} />
        </Row>
        {}
        {advances.length === 0 ? null : (
          <Row
            glyph="↗"
            label={PROPERTY_LABELS.advances}
            testId="issue-advances"
            valueRef={priority.advancesValue}
          >
            <div className="contents" ref={priority.rowLeft}>
              <IssuePriorityLine disabled={isClosed} inRow issue={issue} />
            </div>
          </Row>
        )}
        {}
        <Row glyph="↑" label={PROPERTY_LABELS.parent} row="parent" valueRef={parentValue}>
          {isClosed || editingField === "parent" ? null : (
            <button
              className={pageHeaderControl}
              onClick={() => onEditingField("parent")}
              ref={parentControl}
              type="button"
              {...pageChrome}
              {...detailsOpener}
            >
              {issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit_parent}
            </button>
          )}
          {issue.parent === null ? (
            none
          ) : (
            <Link
              className={`dispatch-inline-link ${ROW_LINK} ${pageInkText}`}
              to={buildIssuePath({ key: issue.parent, kind: "issue" })}
              {...authorText}
            >
              {issue.parent}
            </Link>
          )}
          {editingField === "parent" ? (
            <div className="contents" {...detailsEditor}>
              <IssueFieldForms
                field="parent"
                isClosed={isClosed}
                issue={issue}
                onClose={closeEditor}
                writes={writes}
              />
            </div>
          ) : null}
          {}
          {writes.parentSaveFailed ? (
            <p className={`w-full text-sm ${pageFailedText}`} id={PARENT_ERROR_ID} role="alert">
              {closedStoppedNote(
                { isClosed, stopped: writes.updateIssue.error instanceof SendStoppedError },
                "the new parent",
                "parent"
              ) ?? writes.parentError}
            </p>
          ) : null}
        </Row>
        {}
        <Row glyph={CALENDAR_PAGE} label={PROPERTY_LABELS.due_date} valueRef={dueDateValue}>
          <DueDateControl
            disabled={isClosed}
            dueDate={issue.due_date}
            inRow
            issueKey={issue.key}
            sayFailure={sayDueDateFailure}
          />
        </Row>
        <Row glyph={SMALL_GLYPH} label={PROPERTY_LABELS.blocked_by} valueRef={blockedByValue}>
          <BlockedByControl
            draft={blockedByDraft}
            editing={blockedByEditing}
            focusFallback={developmentHeading}
            issue={issue}
            onDraft={setBlockedByDraft}
            onEditing={setBlockedByEditing}
            titleOf={titleOf}
            write={blockedByWrite}
          />
          {}
          {standsFailed(blockerTitles) ? (
            <DetailsErrorLine
              error={blockerTitles.error}
              failure={blockerTitles.errorUpdateCount}
              message={TITLES_READ_FAILED}
              {...titlesRetry}
              retrying={blockerTitles.isFetching}
            />
          ) : null}
        </Row>
        {}
        <Row glyph={CIRCLED_DOT} label={PROPERTY_LABELS.blocks} valueRef={blocksValue}>
          {standsFailed(blocking) ? (
            <DetailsErrorLine
              error={blocking.error}
              failure={blocking.errorUpdateCount}
              message="Could not read what this issue blocks."
              onRetry={retryRead(blocking)}
              {...blockingRetry}
              retrying={blocking.isFetching}
            />
          ) : blocking.isPending ? null : blocks.length === 0 ? (
            <span
              className={`outline-none ${pageQuietText}`}
              ref={blocksNone}
              tabIndex={-1}
              {...pageChrome}
            >
              {CONTROL_LABELS.none}
            </span>
          ) : (
            <>
              <IssueList issues={blocks} />
              {standsFailed(waitingTitles) ? (
                <DetailsErrorLine
                  error={waitingTitles.error}
                  failure={waitingTitles.errorUpdateCount}
                  message={TITLES_READ_FAILED}
                  {...waitingRetry}
                  retrying={waitingTitles.isFetching}
                />
              ) : null}
            </>
          )}
        </Row>
        <Row glyph={HOUSE} label={PROPERTY_LABELS.repository} valueRef={repoValue}>
          <RepoControl
            disabled={isClosed}
            inRow
            issueKey={issue.key}
            project={issue.project}
            projectsFreshness={EVENT_FRESH}
            repo={issue.repo}
            resolvedRepo={issue.resolved_repo}
            sayFailure={sayRepoFailure}
          />
        </Row>
        {}
        <Row
          glyph={RIGHT_OVER_LEFT_ARROWS}
          label={PROPERTY_LABELS.pull_request}
          valueRef={pullRequestPages.list}
        >
          {pullRequests.length === 0 ? none : null}
          {readingDevelopment ? (
            <>
              {pullRequests.slice(0, pullRequestPages.drawn).map((link) => (
                <GitHubLink key={link.url} link={link} />
              ))}
              {pullRequestPages.more(pullRequests.length)}
            </>
          ) : null}
        </Row>
        {otherLinks.length === 0 ? null : (
          <Row glyph="↗" label={PROPERTY_LABELS.external_links} valueRef={linkPages.list}>
            {readingDevelopment ? (
              <>
                {otherLinks.slice(0, linkPages.drawn).map((link) => (
                  <GitHubLink key={link.url} link={link} />
                ))}
                {linkPages.more(otherLinks.length)}
              </>
            ) : null}
          </Row>
        )}
        <Row glyph={FLAG} label={PROPERTY_LABELS.claim}>
          <IssueClaimControl issue={issue} writes={writes} />
        </Row>
        <Row glyph="→" label={PROPERTY_LABELS.route} row="route" valueRef={routeValue}>
          <IssueRouteControl
            controlRef={routeControl}
            editing={editingField === "route"}
            isClosed={isClosed}
            issue={issue}
            onEdit={() => onEditingField("route")}
            writes={writes}
          />
          {editingField === "route" ? (
            <div className="contents" {...detailsEditor}>
              <IssueFieldForms
                field="route"
                isClosed={isClosed}
                issue={issue}
                onClose={closeEditor}
                writes={writes}
              />
            </div>
          ) : null}
          {}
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
              onRetry={isClosed ? undefined : writes.drafts.retry}
              refused={writes.updateIssue.isPending}
              {...routeRetry}
            />
          ) : null}
        </Row>
        {}
        <Row glyph={GRID_SQUARE} label={PROPERTY_LABELS.components} valueRef={componentPages.list}>
          <div className="contents" data-node-words="">
            <IssueComponentsLine inRow issue={issue} limit={componentPages.drawn} />
          </div>
          {componentPages.more(
            componentChips,
            (index) => componentPages.list.current?.querySelectorAll(COMPONENT_CHIP)[index]
          )}
        </Row>
        {issue.progress?.tasks === null || issue.progress?.tasks === undefined ? null : (
          <Row glyph={TICKED_BOX} label={PROPERTY_LABELS.tasks}>
            <span data-testid="issue-progress-tasks" {...pageChrome}>
              <span {...authorText}>
                {issue.progress.tasks.done}/{issue.progress.tasks.total}
              </span>{" "}
              {issue.progress.tasks.total === 1 ? PROGRESS_NOUNS.task : PROGRESS_NOUNS.tasks}
            </span>
          </Row>
        )}
        {}
        <div className="flex min-w-0 flex-wrap items-center gap-2 py-2" ref={priority.addRow}>
          <IssueAddMenu
            drawerBox={drawerBox}
            isClosed={isClosed}
            issue={issue}
            onOpenField={onEditingField}
            panel={panel}
          />
          {advances.length === 0 ? (
            <div className="contents" data-testid="issue-advances" ref={priority.besideAddLeft}>
              <IssuePriorityLine disabled={isClosed} inRow issue={issue} />
            </div>
          ) : null}
        </div>
      </PropertySection>
      <PropertySection drawerBox={drawerBox} name="people" sections={sections}>
        <Row glyph={SMILING_FACE} label={PROPERTY_LABELS.opened_by}>
          {issue.created_by == null ? (
            none
          ) : (
            <span {...authorText}>
              <AgentName actor={issue.created_by} author inline />
            </span>
          )}
        </Row>
        <DetailsPeople issue={issue} state={state} />
      </PropertySection>
      <PropertySection
        drawerBox={drawerBox}
        headingRef={referencesHeading}
        name="references"
        sections={sections}
      >
        {}
        <Row glyph={LINED_SQUARE} label={PROPERTY_LABELS.approval}>
          <div className="contents" data-node-words="">
            <ApprovalSteps
              actions={!approvalWaits}
              entries={approvalEntries}
              primaryArtifactId={issue.primary_artifact_id}
              reasons
              size="compact"
              testId="issue-details-approval-steps"
              versions={{ asks: issue.open_asks ?? [], issueKey: issue.key }}
            />
          </div>
        </Row>
        <Row valueRef={referencesValue} wide>
          {}
          {issue.referenced_by_count === 0 ? (
            <span
              className={`inline-flex min-h-11 items-center text-sm md:min-h-0 ${pageQuietText}`}
            >
              {referencedByControlName(0)}
            </span>
          ) : (
            <button
              aria-controls={referencesPanelId}
              aria-expanded={referencesOpen}
              className={`inline-flex min-h-11 items-center text-left text-sm font-medium md:min-h-0 ${ROW_LINK} ${pageInkText}`}
              onClick={() => setReferencesOpen((open) => !open)}
              ref={referencesControl}
              type="button"
            >
              {referencedByControlName(referencesListed)}
            </button>
          )}
          {}
          {referencesOpen && readingReferences ? (
            <ReferencedBy
              className="w-full"
              page
              pages={referencePages}
              reference={issueReference}
              {...referencesRetry}
              toggle={{ id: referencesPanelId }}
            />
          ) : null}
        </Row>
        {}
        <Row
          glyph={LINED_SQUARE}
          label={
            <>
              {PROPERTY_LABELS.files} · <span {...authorText}>{artifacts.length}</span>
            </>
          }
          wide
        >
          {artifacts.length === 0 ? (
            none
          ) : (
            <ul
              className="flex w-full min-w-0 flex-col"
              data-testid="issue-files"
              ref={filePages.list}
            >
              {artifacts.slice(0, filePages.drawn).map((artifact) => (
                <li key={artifact.id}>
                  <Link
                    className={`grid w-full grid-cols-[16px_minmax(0,1fr)_auto] items-baseline gap-2 rounded-md p-1 text-sm ${pageInkText} ${pageRowHoverBg}`}
                    to={buildIssuePath({ key: issue.key, kind: "artifact", slug: artifact.slug })}
                  >
                    <span aria-hidden="true" className={pageQuietText}>
                      {artifact.kind === "image" ? SQUARE_IN_SQUARE : LINED_SQUARE}
                    </span>
                    <span className="min-w-0 [overflow-wrap:anywhere]" {...authorText}>
                      {artifact.name}
                    </span>
                    <span className={`text-xs whitespace-nowrap ${pageQuietText}`} {...pageChrome}>
                      {artifact.kind === "doc"
                        ? FILE_WORDS.doc
                        : artifact.kind === "image"
                          ? FILE_WORDS.image
                          : FILE_WORDS.file}
                      {artifact.versions === null || artifact.versions.length === 0 ? null : (
                        <span {...authorText}> v{artifact.versions.length}</span>
                      )}
                    </span>
                  </Link>
                </li>
              ))}
            </ul>
          )}
          {filePages.more(artifacts.length)}
        </Row>
      </PropertySection>
      <DetailsFocusedNode issue={issue} state={state} />
      <IssuePins
        dismissed={
          state === undefined ? undefined : (stateForIssue(state, issue.key).dismissed ?? [])
        }
        issueKey={issue.key}
      />
      <DetailsHistory issue={issue} state={state} />
    </div>
  );
}
