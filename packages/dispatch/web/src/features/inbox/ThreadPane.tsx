import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useCallback, useMemo } from "react";

import type { Ask, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { inlineWarningText } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { isDecisionAsk } from "./ask-decision";
import type { InboxOpenTiming } from "./inbox-open-timing";
import { useInboxAskRead } from "./inbox-row-reads";
import { threadDocument } from "./list-row";
import { DocumentPane, type DocumentPaneProps, PaneFrame, type PaneThread } from "./PaneDocument";
import { type QuestionDocument, ThreadPaneHead } from "./ReadingPaneHead";
import { ThreadBody } from "./ThreadBody";

function ThreadSubject({ thread }: { thread: MyReplyRow }): ReactNode {
  const deleted = postDeletion(thread);
  return (
    <h2
      className={`flex min-w-0 items-baseline gap-1 text-sm font-semibold ${textPrimaryOnCanvas}`}
      data-inbox-thread-subject=""
    >
      <PostPreview
        taskComments={EMPTY_CUT}
        className="min-w-0"
        deleted={deleted}
        lines={1}
        markdown={thread.subject}
        source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
        surface="my-reply-subject"
        tree={thread.subject_tree}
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
}

function ThreadAlone({
  body,
  children,
  early = false,
  fallback = false,
  textChanged = false,
  thread,
}: Omit<ThreadBodyProps, "quote"> & { children: ReactNode; early?: boolean }): ReactNode {
  return (
    <div
      data-inbox-pane-body={body}
      data-inbox-pane-early={early ? "" : undefined}
      data-inbox-pane-fallback={fallback ? "" : undefined}
    >
      <ThreadSubject thread={thread} />
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      {children}
    </div>
  );
}

function ThreadBodyContent({ quote, ...pane }: ThreadBodyProps): ReactNode {
  return (
    <ThreadAlone {...pane}>
      <InboxOpenPaintScope threadId={pane.thread.thread_id}>
        <ThreadBody openAtFirstUnread quote={quote} thread={pane.thread} />
      </InboxOpenPaintScope>
    </ThreadAlone>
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
}): ReactNode {
  const fallback = useMemo(
    () => <ThreadBodyContent body={body} fallback quote thread={thread} />,
    [body, thread]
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
        : {
            alone: (host, fallback) => (
              <ThreadAlone body={body} early={!fallback} fallback={fallback} thread={thread}>
                {host}
              </ThreadAlone>
            ),
            blockId: anchorBlockId,
            body: (placed, fallback) => (
              <ThreadBody openAtFirstUnread={!placed} quote={fallback} thread={thread} />
            ),
            markId: anchorMarkId,
          },
    [anchorBlockId, anchorMarkId, body, thread]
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

export function ThreadPane({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    return <ThreadBodyPane body="agent" quote={false} thread={row} />;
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
    />
  );
}
