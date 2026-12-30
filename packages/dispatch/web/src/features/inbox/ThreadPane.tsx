import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useCallback, useMemo } from "react";

import type { Ask, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { isDecisionAsk } from "./ask-decision";
import type { InboxOpenTiming } from "./inbox-open-timing";
import { useInboxAskRead } from "./inbox-row-reads";
import { threadDocument } from "./list-row";
import { DocumentPane, type DocumentPaneProps, PaneFrame, type PaneThread } from "./PaneDocument";
import { type QuestionDocument, ThreadPaneHead } from "./ReadingPaneHead";
import { ThreadAlone, type ThreadBodyProps, type ThreadPaneBody } from "./ThreadAlone";
import { ThreadBody, type TurnActions } from "./ThreadBody";
import { WithinIssueContext } from "./within-issue";

function ThreadBodyContent({
  quote,
  turnActions,
  ...pane
}: ThreadBodyProps & { turnActions?: TurnActions }): ReactNode {
  return (
    <ThreadAlone {...pane}>
      <InboxOpenPaintScope threadId={pane.thread.thread_id}>
        <ThreadBody
          openAtFirstUnread
          quote={quote}
          thread={pane.thread}
          turnActions={turnActions}
        />
      </InboxOpenPaintScope>
    </ThreadAlone>
  );
}

export interface AskThreadFrame {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly after: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly head: ReactNode;
  readonly label: string;
}

function ThreadBodyPane({
  frame,
  ...pane
}: ThreadBodyProps & { frame?: AskThreadFrame; turnActions?: TurnActions }): ReactNode {
  return (
    <PaneFrame
      head={frame?.head ?? <ThreadPaneHead thread={pane.thread} />}
      label={frame?.label ?? "Selected thread"}
    >
      <ThreadBodyContent {...pane} />
      {frame?.after}
    </PaneFrame>
  );
}

function ThreadDocumentBody({
  anchor,
  artifactId,
  blockId,
  body,
  decision,
  frame,
  issueKey,
  loadingName,
  questionDocument,
  thread,
  turnActions,
}: {
  anchor: { blockId: string; markId: string | null } | undefined;
  artifactId: string;
  blockId: string;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  decision: { readonly ask: Ask; readonly open: InboxOpenTiming | undefined } | undefined;
  frame?: AskThreadFrame;
  issueKey: string | null;
  loadingName: string;
  questionDocument: QuestionDocument | undefined;
  thread: MyReplyThreadRow;
  turnActions?: TurnActions;
}): ReactNode {
  const fallback = useMemo(
    () => <ThreadBodyContent body={body} fallback quote thread={thread} turnActions={turnActions} />,
    [body, thread, turnActions]
  );
  const frameHead = frame?.head;
  const head = useCallback<DocumentPaneProps["head"]>(
    (document) =>
      frameHead ?? (
        <ThreadPaneHead
          questionDocument={document.showsDocument ? questionDocument : undefined}
          sectionBlockId={
            thread.kind === "comment" && thread.document === undefined
              ? undefined
              : document.sectionBlockId
          }
          thread={thread}
        />
      ),
    [frameHead, questionDocument, thread]
  );
  const anchorBlockId = anchor?.blockId;
  const anchorMarkId = anchor?.markId;
  const paneThread = useMemo<PaneThread | undefined>(
    () =>
      anchorBlockId === undefined || anchorMarkId === undefined
        ? undefined
        : { blockId: anchorBlockId, body, markId: anchorMarkId, row: thread, turnActions },
    [anchorBlockId, anchorMarkId, body, thread, turnActions]
  );
  const decisionAsk = decision?.ask;
  const decisionOpen = decision?.open;
  const decisionOwner = decision === undefined ? undefined : threadDocument(thread);
  const paneDecision = useMemo(
    () =>
      decisionAsk === undefined
        ? undefined
        : { ask: decisionAsk, initialThread: undefined, open: decisionOpen, owner: decisionOwner },
    [decisionAsk, decisionOpen, decisionOwner]
  );
  return (
    <DocumentPane
      after={frame?.after}
      artifactId={artifactId}
      blockId={blockId}
      decision={paneDecision}
      fallback={fallback}
      head={head}
      issueKey={issueKey}
      item={thread.thread_id}
      label={frame?.label ?? "Selected thread"}
      loadingName={loadingName}
      paneBody={body}
      thread={paneThread}
    />
  );
}

export function AskThreadPane({
  frame,
  thread,
}: {
  frame?: AskThreadFrame;
  thread: MyReplyThreadRow;
}): ReactNode {
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  const ask = read.data?.ask;
  const questionDocument = useMemo<QuestionDocument | undefined>(
    () =>
      ask === undefined || !isDecisionAsk(ask) || ask.issue_key === null
        ? undefined
        : { blockId: ask.block_id, document: ask.block_artifact, issueKey: ask.issue_key },
    [ask]
  );
  if (ask !== undefined && isDecisionAsk(ask) && ask.id === thread.thread_id) {
    return (
      <ThreadDocumentBody
        anchor={undefined}
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        body="ask"
        decision={{ ask, open }}
        frame={frame}
        issueKey={ask.issue_key}
        loadingName={thread.document?.name ?? "the document"}
        questionDocument={questionDocument}
        thread={thread}
      />
    );
  }
  return <ThreadBodyPane body="ask" frame={frame} quote={false} thread={thread} />;
}

export function ThreadPane({
  thread,
  turnActions,
  withinIssue,
}: {
  thread: MyReplyRow;
  turnActions?: TurnActions;
  withinIssue?: string;
}): ReactNode {
  return (
    <WithinIssueContext.Provider value={withinIssue}>
      <ThreadPaneContent thread={thread} turnActions={turnActions} />
    </WithinIssueContext.Provider>
  );
}

function ThreadPaneContent({
  thread,
  turnActions,
}: {
  thread: MyReplyRow;
  turnActions?: TurnActions;
}): ReactNode {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    return <ThreadBodyPane body="agent" quote={false} thread={row} turnActions={turnActions} />;
  }
  if (row.kind === "ask") {
    return <AskThreadPane thread={row} />;
  }
  const anchor = row.anchor;
  const blockId = anchor?.block_id;
  const inDocument = row.kind === "comment" && anchor !== undefined;
  if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined) {
    return (
      <ThreadDocumentBody
        anchor={{ blockId, markId: anchor.mark_id }}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        body="document"
        decision={undefined}
        issueKey={row.issue?.key ?? null}
        loadingName={
          row.document?.name ??
          (row.issue === undefined ? "the document" : `${row.issue.key}'s document`)
        }
        questionDocument={undefined}
        thread={row}
        turnActions={turnActions}
      />
    );
  }
  const ofDocument = inDocument || row.document !== undefined;
  return (
    <ThreadBodyPane
      body={ofDocument ? "document" : "issue"}
      fallback={ofDocument}
      quote={inDocument}
      textChanged={inDocument && anchor.orphaned}
      thread={row}
      turnActions={turnActions}
    />
  );
}
