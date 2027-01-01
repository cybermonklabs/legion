import { CLEARANCE_FOR_28 } from "@legion/design/ui";
import type { QueryKey } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Artifact, Ask } from "../../api/types";
import { approvalPillClassName, pageDraftPillClassName } from "../../components/Pill";
import { type PageWords, usePageWords } from "../../components/tooltips";
import {
  pageInkText,
  pageMutedText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import {
  APPROVAL_NOT_REQUESTED_LABEL,
  ApprovalChip,
  approvalVersion,
  documentVersion,
} from "../doc/ApprovalChip";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { documentSourceOf } from "../refs/text-references";
import type { StepEntry } from "./gated-steps";

const VALUE_WRAPS = "max-w-full [overflow-wrap:anywhere]";

export interface ApprovalVersions {
  readonly asks: readonly Ask[];
  readonly issueKey: string;
}

function approvalLinkVersion(document: Artifact, asks: readonly Ask[]): number | undefined {
  const approval = document.approval;
  if (approval === undefined || approval.state === "draft") return undefined;
  if (approval.state !== "awaiting") return approvalVersion(approval);
  let named: number | undefined;
  for (const ask of asks) {
    const request = ask.kind === "approval" && ask.state === "open" ? ask.approval : undefined;
    if (request === undefined) continue;
    const listed = request.documents?.find((entry) => entry.artifact_id === document.id);
    if (listed !== undefined) {
      named = listed.version;
      break;
    }
    if (request.artifact_id === document.id) {
      named = request.version;
      break;
    }
  }
  return named ?? documentVersion(approval, document.id);
}

function ApprovalVersionLink({
  document,
  issueKey,
  version,
  words,
}: {
  document: Artifact;
  issueKey: string;
  version: number;
  words: PageWords;
}): ReactNode {
  return (
    <Link
      className={`dispatch-inline-link text-xs underline ${pageInkText}`}
      data-approval-version={document.id}
      to={buildIssuePath({ key: issueKey, kind: "artifact", slug: document.slug, version })}
    >
      <span className={VALUE_WRAPS} {...words.authorText}>{`${document.name},`}</span>{" "}
      <span {...words.pageChrome}>{words.CONTROL_LABELS.version.toLowerCase()}</span>{" "}
      <span className={VALUE_WRAPS} {...words.authorText}>
        {version}
      </span>
    </Link>
  );
}

function StepState({
  actions,
  actionsOn,
  actionsTogether,
  entry,
  primaryArtifactId,
  primaryPageVersion,
  primaryReads,
  read,
  size,
  versions,
}: {
  actions: boolean;
  actionsOn: readonly string[] | undefined;
  actionsTogether: boolean;
  entry: StepEntry;
  primaryArtifactId: string;
  primaryPageVersion: number | undefined;
  primaryReads: readonly QueryKey[] | undefined;
  read: QueryKey;
  size: "compact" | "default";
  versions: ApprovalVersions | undefined;
}): ReactNode {
  const page = usePageWords();
  const { document } = entry;
  if (document?.approval === undefined || document.approval.state === "draft") {
    return (
      <span
        className={
          page === null ? approvalPillClassName("draft", size) : pageDraftPillClassName(size)
        }
        {...page?.pageChrome}
      >
        {page?.CONTROL_LABELS.not_requested ?? APPROVAL_NOT_REQUESTED_LABEL}
      </span>
    );
  }
  const version =
    page === null || versions === undefined
      ? undefined
      : approvalLinkVersion(document, versions.asks);
  const actionsDocument =
    page === null || actionsOn === undefined || actionsOn.length < 2
      ? undefined
      : page.CONTROL_LABELS[`approval_document_${entry.step}` as const];
  return (
    <>
      <ApprovalChip
        actionsDocument={actionsDocument}
        alsoReads={document.id === primaryArtifactId ? primaryReads : undefined}
        artifact={document}
        keepActionsTogether={actionsTogether}
        layout="contents"
        pageVersion={document.id === primaryArtifactId ? primaryPageVersion : undefined}
        read={read}
        showActions={
          actions &&
          (actionsOn === undefined
            ? document.id === primaryArtifactId
            : actionsOn.includes(document.id))
        }
        size={size}
        variant="header"
      />
      {page === null || versions === undefined || version === undefined ? null : (
        <ApprovalVersionLink
          document={document}
          issueKey={versions.issueKey}
          version={version}
          words={page}
        />
      )}
    </>
  );
}

function StepReason({ entry }: { entry: StepEntry }): ReactNode {
  const page = usePageWords();
  const approval = entry.document?.approval;
  if (approval === undefined || approval.state !== "changes_requested") {
    return null;
  }
  const version = approvalVersion(approval);
  const reason = approval.reason ?? null;
  const reasonBody =
    reason === null ? null : (
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={reason}
        source={documentSourceOf(entry.document?.id, entry.document?.issue_key)}
        surface="approval-review-reason"
        tree={approval.reason_tree}
        variant="inline"
        wholeText
      />
    );
  return (
    <p
      className={`min-w-0 text-xs [overflow-wrap:anywhere] ${page === null ? textSecondaryOnSurface : pageMutedText}`}
      data-approval-step-reason={entry.step}
      {...page?.pageChrome}
    >
      {`${entry.label}: `}
      {approval.by === undefined ? (
        `Changes requested on v${version}`
      ) : (
        <>
          <AgentName actor={approval.by} inline />
          {` requested changes on v${version}`}
        </>
      )}
      {reasonBody === null ? null : (
        <>
          {" · "}
          {}
          {page === null ? (
            reasonBody
          ) : (
            <span className={VALUE_WRAPS} {...page.authorText}>
              {reasonBody}
            </span>
          )}
        </>
      )}
    </p>
  );
}

export function ApprovalSteps({
  actions = true,
  actionsOn,
  entries,
  layout = "block",
  primaryArtifactId,
  primaryPageVersion,
  primaryReads,
  read,
  reasons = true,
  size = "default",
  testId = "issue-approval-steps",
  versions,
}: {
  actions?: boolean;
  actionsOn?: readonly string[];
  entries: StepEntry[];
  layout?: "block" | "contents";
  primaryArtifactId: string;
  primaryPageVersion?: number | undefined;
  primaryReads?: readonly QueryKey[] | undefined;
  read: QueryKey;
  reasons?: boolean;
  size?: "compact" | "default";
  testId?: string;
  versions?: ApprovalVersions;
}): ReactNode {
  const page = usePageWords();
  const contents = layout === "contents";
  return (
    <div className={reasons && !contents ? "flex w-full min-w-0 flex-col gap-2" : "contents"}>
      <ul
        aria-label="Approvals"
        className={
          contents
            ? "contents"
            : size === "compact"
              ? `flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 ${CLEARANCE_FOR_28}`
              : `flex w-full min-w-0 flex-wrap items-center gap-x-4 gap-y-2 ${CLEARANCE_FOR_28}`
        }
        data-testid={testId}
      >
        {entries.map((entry) => (
          <li
            className={
              contents
                ? "contents"
                : `flex min-w-0 flex-wrap items-center gap-2 ${CLEARANCE_FOR_28}`
            }
            data-approval-step={entry.step}
            key={entry.step}
          >
            <span
              className={`text-xs font-medium ${page === null ? textMutedOnSurface : pageMutedText}`}
            >
              {entry.label}
            </span>
            <StepState
              actions={actions}
              actionsOn={actionsOn}
              actionsTogether={contents}
              entry={entry}
              primaryArtifactId={primaryArtifactId}
              primaryPageVersion={primaryPageVersion}
              primaryReads={primaryReads}
              read={read}
              size={size}
              versions={versions}
            />
          </li>
        ))}
      </ul>
      {reasons ? entries.map((entry) => <StepReason entry={entry} key={entry.step} />) : null}
    </div>
  );
}
