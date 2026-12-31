import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { usePaintMark } from "../../components/list/paint-mark";
import { inlineWarningText } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import type { ProofDocumentProps } from "../doc/ProofDocument";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { isDecisionAsk } from "./ask-decision";
import { useInboxAskRead, useInboxOpenResult } from "./inbox-open-timing";
import { DocumentPane, PaneFrame } from "./PaneDocument";
import { type QuestionDocument, ThreadPaneHead } from "./ReadingPaneHead";
import { useRedactedHistoryQuestion } from "./readable-approval";
import { ThreadBody, type TurnActions } from "./ThreadBody";
import { threadSubjectSource } from "./ThreadTitle";
import { WithinIssueContext } from "./within-issue";

function ThreadSubject({ thread }: { thread: MyReplyRow }): ReactNode {
  const deleted = postDeletion(thread);
  const mark = usePaintMark();
  const redacted = useRedactedHistoryQuestion(thread.subject, thread.approval_documents);
  return (
    <h2
      className={`flex min-w-0 items-baseline gap-1 text-sm font-semibold ${textPrimaryOnCanvas}`}
      data-inbox-thread-subject=""
    >
      <PostPreview
        taskComments={EMPTY_CUT}
        className="min-w-0"
        deleted={deleted}
        elementTiming={mark}
        lines={1}
        markdown={redacted ?? thread.subject}
        source={redacted === undefined ? threadSubjectSource(thread) : undefined}
        surface="my-reply-subject"
        tree={redacted === undefined ? thread.subject_tree : undefined}
        wholeText={!thread.subject_piece}
      />
      <EditedMark at={thread.edited_at} className="shrink-0" deleted={deleted} />
    </h2>
  );
}

type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

interface ThreadBodyProps {
  body: ThreadPaneBody;
  fallback?: boolean;
  quote: boolean;
  textChanged?: boolean;
  thread: MyReplyRow;
  turnActions?: TurnActions;
}

function ThreadBodyContent({
  body,
  fallback = false,
  quote,
  textChanged = false,
  thread,
  turnActions,
}: ThreadBodyProps): ReactNode {
  return (
    <div data-inbox-pane-body={body} data-inbox-pane-fallback={fallback ? "" : undefined}>
      <ThreadSubject thread={thread} />
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      <ThreadBody openAtFirstUnread quote={quote} thread={thread} turnActions={turnActions} />
    </div>
  );
}

export interface AskThreadFrame {
  readonly after: ReactNode;
  readonly head: ReactNode;
  readonly label: string;
}

function ThreadBodyPane({
  frame,
  ...pane
}: ThreadBodyProps & { frame?: AskThreadFrame }): ReactNode {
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
  anchoredThread,
  artifactId,
  blockId,
  body,
  frame,
  issueKey,
  loadingName,
  questionDocument,
  thread,
  turnActions,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifactId: string;
  blockId: string;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  frame?: AskThreadFrame;
  issueKey: string | null;
  loadingName: string;
  questionDocument: QuestionDocument | undefined;
  thread: MyReplyThreadRow;
  turnActions?: TurnActions;
}): ReactNode {
  return (
    <DocumentPane
      after={frame?.after}
      anchoredThread={anchoredThread}
      artifactId={artifactId}
      blockId={blockId}
      fallback={
        <ThreadBodyContent body={body} fallback quote thread={thread} turnActions={turnActions} />
      }
      head={(document) =>
        frame?.head ?? (
          <ThreadPaneHead
            questionDocument={document.showsDocument ? questionDocument : undefined}
            sectionBlockId={
              thread.kind === "comment" && thread.document === undefined
                ? undefined
                : document.sectionBlockId
            }
            thread={thread}
          />
        )
      }
      issueKey={issueKey}
      item={thread.thread_id}
      label={frame?.label ?? "Selected thread"}
      loadingName={loadingName}
      paneBody={body}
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
  const decision = ask !== undefined && isDecisionAsk(ask);
  useInboxOpenResult(
    open,
    read.isSuccess && decision && ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id,
    "ask"
  );
  if (decision) {
    return (
      <ThreadDocumentBody
        anchoredThread={undefined}
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        body="ask"
        frame={frame}
        issueKey={ask.issue_key}
        loadingName={thread.document?.name ?? "the document"}
        questionDocument={
          ask.issue_key === null
            ? undefined
            : { blockId: ask.block_id, document: ask.block_artifact, issueKey: ask.issue_key }
        }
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
        anchoredThread={{
          blockId,
          children: <ThreadBody thread={thread} turnActions={turnActions} />,
          markId: anchor.mark_id,
        }}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        body="document"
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
