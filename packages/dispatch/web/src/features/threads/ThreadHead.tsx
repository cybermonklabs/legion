import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { InboxThreadType, MyReplyRow, OpenAskOwner } from "../../api/types";
import { PriorityControl } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { UrgencyHeadWord } from "../../components/list/urgency";
import { askUrgency } from "../../components/list/urgency-words";
import { RefusalHost } from "../../components/refusal-host";
import { dsCardHead, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import {
  AskMoreMenu,
  askSettledState,
  IssueUnit,
  KindLabel,
  sessionHandles,
} from "../inbox/AskFrameHead";
import type { OwnedAsk } from "../inbox/ask-name";
import { DismissControl } from "../inbox/DismissControl";
import { useHeadNote } from "../inbox/head-note";
import type { InboxListRow } from "../inbox/list-row";
import { ThreadMarkCheckbox } from "../inbox/MarkCheckbox";
import { PaneItemHead, usePaneItemHead } from "../inbox/pane-item-nav";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { useControlName } from "../inbox/useControlName";
import { useWithinIssue } from "../inbox/within-issue";
import { issuePriority, type PriorityView } from "../issue/issue-priority";
import { buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { buildDispatchReference, type DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";

type ThreadHeadOwner = OpenAskOwner | { session: { id: string; name: string } } | null;

export type ThreadHeadAsk = OwnedAsk;

type ThreadMoreProps = Omit<Parameters<typeof AskMoreMenu>[0], "label" | "namesQuestion">;

function AskThreadMore({ ask, ...more }: ThreadMoreProps & { ask: OwnedAsk }): ReactNode {
  const { name, reads } = useControlName(ask, undefined);
  return (
    <>
      <AskMoreMenu {...more} label={name} namesQuestion />
      {reads}
    </>
  );
}

export interface ThreadHeadProps {
  ask?: ThreadHeadAsk;
  dismissThread?: MyReplyRow;
  issueStatus?: string;
  kind: InboxThreadType;
  mark?: {
    marked: boolean;
    onMark: (id: string, range: boolean) => void;
    row: InboxListRow;
    thread: MyReplyRow;
  };
  openPage: string;
  owner: ThreadHeadOwner;
  priority?: PriorityView;
  reference?: DispatchReferenceRoute;
}

export function ThreadHead({
  ask,
  dismissThread,
  issueStatus,
  kind,
  mark,
  openPage,
  owner,
  priority,
  reference,
}: ThreadHeadProps): ReactNode {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const inPaneHead = usePaneItemHead();
  const issue = owner !== null && "issue" in owner ? owner.issue : undefined;
  const document = owner !== null && "document" in owner ? owner.document : undefined;
  const session = owner !== null && "session" in owner ? owner.session : undefined;
  const needsIssue = issue !== undefined && (issueStatus === undefined || priority === undefined);
  const issueRead = useQuery({ ...issueQuery(issue?.key), enabled: needsIssue });
  const status = issueStatus ?? issueRead.data?.status;
  const issueClosed =
    issueRead.data === undefined ? status === "done" : issueRead.data.closed_at !== null;
  const within = useWithinIssue(issue?.key);
  const showOwner = !inReadingView && owner !== null && !within;
  const shownPriority =
    priority ?? (issueRead.data === undefined ? undefined : issuePriority(issueRead.data));
  const [refusalHost, setRefusalHost] = useState<HTMLSpanElement | null>(null);
  const frame = useRef<HTMLDivElement>(null);
  useHeadNote(frame, refusalHost);
  const settled = ask === undefined || ask.state === "open" ? undefined : askSettledState(ask);
  const sessionAuthor =
    session === undefined
      ? ask === undefined
        ? undefined
        : sessionHandles(ask.author)
      : { id: session.id, title: session.name || undefined };
  const issuePart = showOwner ? (
    <span className="flex min-w-0 items-center gap-2" data-ask-head-issue="">
      {mark === undefined ? null : <ThreadMarkCheckbox {...mark} />}
      {issue === undefined ? null : (
        <IssueUnit
          className="min-w-0 flex-1"
          elementTiming="inbox-content"
          issueKey={issue.key}
          title={issue.title}
        />
      )}
      {document === undefined ? null : (
        <Link
          className={`min-w-0 py-1 text-sm hover:underline ${pageInkText}`}
          to={buildProjectPath({
            kind: "document",
            project: document.project,
            slug: document.slug,
          })}
          {...referenceTriggerProps({
            kind: "document",
            project: document.project,
            slug: document.slug,
          })}
        >
          <span {...{ elementtiming: "inbox-content" }}>
            <span className={pageMutedText}>{document.project}</span>
            {` ${document.name}`}
            <span className={pageMutedText}> · Project document</span>
          </span>
        </Link>
      )}
      {session === undefined ? null : (
        <WorkspaceLink
          className={`min-w-0 truncate text-sm font-semibold ${pageInkText}`}
          title={session.name}
          to={openPage}
          {...{ elementtiming: "inbox-content" }}
        >
          {session.name}
        </WorkspaceLink>
      )}
    </span>
  ) : null;
  const controlsPart = (
    <span
      className={`flex min-w-0 items-center gap-2 pointer-coarse:gap-3 ${
        showOwner ? "@max-[44rem]/askhead:col-span-2 @max-[44rem]/askhead:row-start-2" : ""
      }`}
      data-ask-head-controls=""
    >
      {issue === undefined || shownPriority === undefined ? null : (
        <span className="inline-flex shrink-0" data-ask-head-priority="" data-ask-priority="">
          <RefusalHost.Provider value={refusalHost}>
            <PriorityControl
              compact
              disabled={issueClosed}
              issueKey={issue.key}
              priority={shownPriority}
              variant="design"
            />
          </RefusalHost.Provider>
        </span>
      )}
      {ask?.state === "open" ? <UrgencyHeadWord urgency={askUrgency(ask.urgency)} /> : null}
      {status === undefined && settled?.word === undefined ? null : (
        <span
          className={
            settled?.word === undefined
              ? "inline-flex shrink-0"
              : "inline-flex shrink-0 items-center gap-2 text-xs font-semibold"
          }
          data-ask-head-status=""
        >
          {status === undefined ? null : <StatusGlyph status={status} />}
          {settled?.word === undefined || ask === undefined ? null : (
            <span data-ask-state={ask.state}>
              {settled.word}
              {settled.version === undefined ? null : ` v${settled.version}`}
            </span>
          )}
        </span>
      )}
      <span className="ml-auto flex shrink-0 items-center gap-2">
        {dismissThread === undefined ? null : <DismissControl shown thread={dismissThread} />}
        {ask === undefined ? (
          <AskMoreMenu
            label=""
            namesQuestion={false}
            openPage={openPage}
            reference={reference}
            refusalIn={refusalHost}
            sessionAuthor={sessionAuthor}
          />
        ) : (
          <AskThreadMore
            ask={ask}
            openPage={openPage}
            reference={reference}
            refusalIn={refusalHost}
            sessionAuthor={sessionAuthor}
          />
        )}
      </span>
    </span>
  );
  const kindPart = (
    <span
      className={
        showOwner
          ? "flex self-center justify-self-end @max-[44rem]/askhead:col-start-2 @max-[44rem]/askhead:row-start-1"
          : "flex self-center justify-self-end"
      }
    >
      <KindLabel kind={kind} />
    </span>
  );
  const refusalPart = (
    <span
      // biome-ignore lint/plugin/literal-style: the head's lasting notes lie over the head band's issue line (useHeadNote places them), never below it and never in flow, so nothing moves and they cover no words under the head; z-20 keeps them over the head's words and under main's page menus (pageMenu, z-30), so the open More menu paints over them and takes the presses
      className={`absolute z-20 flex flex-col overflow-y-auto rounded-md border px-2 *:my-auto empty:hidden ${pageHairBorder} ${pagePaperBg}`}
      data-ask-head-refusal=""
      ref={setRefusalHost}
    />
  );
  const copy = reference === undefined ? undefined : buildDispatchReference(reference);
  if (inPaneHead) {
    return (
      <PaneItemHead
        controls={controlsPart}
        copy={copy}
        frame={frame}
        issue={issuePart}
        kind={kindPart}
        refusal={refusalPart}
      />
    );
  }
  return (
    <div className="relative @container/askhead">
      <div
        className={`relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${
          showOwner
            ? "grid-cols-[minmax(0,1fr)_auto_auto] @max-[44rem]/askhead:grid-cols-[minmax(0,1fr)_auto] @max-[44rem]/askhead:gap-y-1"
            : "grid-cols-[minmax(0,1fr)_auto]"
        } ${inReadingView ? "max-md:py-0" : ""} ${dsCardHead}`}
        data-ask-card-actions=""
        data-ask-card-head=""
        data-ask-copy={copy}
        ref={frame}
      >
        {issuePart}
        {controlsPart}
        {kindPart}
        {refusalPart}
      </div>
    </div>
  );
}
