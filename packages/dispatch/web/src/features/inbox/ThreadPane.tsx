import type { MyReplyRow, MyReplyThreadRow } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useContext } from "react";

import { useReadState } from "../../api/page-error";
import { askThreadQuery } from "../../api/queries";
import type { ProofDocumentProps } from "../doc/ProofDocument";
import { unreadWrites } from "../threads/thread-layout";
import { ListedAskContext } from "../writes/read-hold";
import { ASK_CARD_FRAME, AskCard, type AskCardHead } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { isDecisionAsk } from "./ask-decision";
import { useInboxAskRead, useInboxOpenResult } from "./inbox-open-timing";
import { rowApprovalGate, threadOwner } from "./list-row";
import { ListedReadContext, useListedRead } from "./listed-read";
import { type DocumentAtBlock, DocumentPane, KeptPaneFocus, PaneFrame } from "./PaneDocument";
import { PaneCardColumn } from "./pane-card-column";
import { PANE_FILL, usePaneScroll } from "./pane-scroll";
import { ApprovalLines } from "./ReadingPaneHead";
import {
  ColumnThread,
  FramedThread,
  HeadedQuestion,
  HeadedThread,
  SubjectHeading,
  ThreadBody,
  ThreadFrameHead,
  type TurnActions,
  useReplyAskIssueHead,
} from "./ThreadBody";
import { ThreadPaneHead, useReplyAskActs } from "./ThreadPaneHead";
import { WithinIssueContext } from "./within-issue";

type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

interface ThreadBodyProps {
  askHead?: AskCardHead;
  carded?: boolean;
  body: ThreadPaneBody;
  fallback?: boolean;
  quote: boolean;
  textChanged?: boolean;
  thread: MyReplyRow;
  turnActions?: TurnActions;
}

function ThreadBodyContent({
  askHead,
  body,
  fallback = false,
  quote,
  textChanged = false,
  thread,
  turnActions,
}: ThreadBodyProps): ReactNode {
  const pane = usePaneScroll();
  return (
    <div
      className={pane === null ? undefined : PANE_FILL}
      data-inbox-pane-body={body}
      data-inbox-pane-fallback={fallback ? "" : undefined}
    >
      <HeadedThread value={thread}>
        <ThreadBody
          approvalLines={body !== "ask"}
          askHead={askHead}
          openAtFirstUnread
          quote={quote}
          textChanged={textChanged}
          thread={thread}
          turnActions={turnActions}
        />
      </HeadedThread>
    </div>
  );
}

export interface AskThreadFrame {
  // biome-ignore lint/plugin/free-element-prop: the pane places it under the card of the thread; DonePane draws an answered item's tail there, and DonePane imports this file
  readonly after: ReactNode;
  readonly label: string;
}

function ThreadPaneCard({
  children,
  thread,
}: {
  children: ReactNode;
  thread: MyReplyRow;
}): ReactNode {
  return (
    <article className={`${ASK_CARD_FRAME} ${PANE_FILL}`} data-inbox-thread-card={thread.thread_id}>
      <FramedThread value={true}>
        <ThreadFrameHead value={<ThreadPaneHead thread={thread} />}>{children}</ThreadFrameHead>
      </FramedThread>
    </article>
  );
}

export function PaneCard({ children }: { children: ReactNode }): ReactNode {
  const pane = usePaneScroll();
  return (
    <article className={pane === null ? ASK_CARD_FRAME : `${ASK_CARD_FRAME} ${PANE_FILL}`}>
      {pane === null ? children : <PaneCardColumn pane={pane}>{children}</PaneCardColumn>}
    </article>
  );
}

function ThreadBodyPane({
  frame,
  ...pane
}: ThreadBodyProps & { frame?: AskThreadFrame }): ReactNode {
  return (
    <PaneFrame after={frame?.after} label={frame?.label ?? "Selected thread"}>
      {pane.carded === true ? (
        <ThreadBodyContent {...pane} />
      ) : (
        <ThreadPaneCard thread={pane.thread}>
          <ThreadBodyContent {...pane} />
        </ThreadPaneCard>
      )}
    </PaneFrame>
  );
}

function ThreadDocumentBody({
  anchoredThread,
  around,
  askHead,
  artifactId,
  blockId,
  body,
  frame,
  hostedBlockId,
  issueKey,
  loadingName,
  thread,
  turnActions,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  // biome-ignore lint/plugin/free-element-prop: PaneDocument hands the drawn document to this callback, which wraps it in the card with a head read from the document (at); a typed place would make PaneDocument build the ask card
  around: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  askHead?: AskCardHead;
  artifactId: string;
  blockId: string;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  frame?: AskThreadFrame;
  hostedBlockId?: string;
  issueKey: string | null;
  loadingName: string;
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
        body === "ask" ? (
          <ThreadBodyContent askHead={askHead} body={body} carded fallback quote thread={thread} />
        ) : (
          <ThreadPaneCard thread={thread}>
            <ThreadBodyContent
              body={body}
              fallback
              quote
              thread={thread}
              turnActions={turnActions}
            />
          </ThreadPaneCard>
        )
      }
      around={around}
      hostedBlockId={hostedBlockId}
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
  const { kind, replaced } = useReadState(askThreadQuery(thread.thread_id).queryKey);
  const answer = replaced ? undefined : read.data;
  const copy = useContext(ListedAskContext);
  const listed = useListedRead(
    { data: answer, error: read.error, failureReason: read.failureReason },
    kind !== "refused" && copy?.ask.id === thread.thread_id ? copy : undefined
  );
  const issueHead = useReplyAskIssueHead(thread);
  const ask = answer?.ask;
  const acts = useReplyAskActs(ask);
  const decision = ask !== undefined && isDecisionAsk(ask);
  const head: AskCardHead = {
    ...issueHead,
    actions: {
      ...acts,
      dismissThread: thread,
      openPage: thread.ref,
      oneQuestion: true,
    },
  };
  useInboxOpenResult(
    open,
    read.isSuccess && decision && ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id,
    "ask"
  );
  if (decision) {
    return (
      <KeptPaneFocus item={thread.thread_id}>
        <ThreadDocumentBody
          anchoredThread={undefined}
          around={(document, at) => (
            <HeadedThread value={thread}>
              <HeadedQuestion
                question={at.ready ? ask.question : undefined}
                threadId={thread.thread_id}
              >
                <AskCard
                  approvalState={
                    <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
                  }
                  ask={thread.document === undefined ? ask : { ...ask, document: thread.document }}
                  documentPanel={document}
                  documentLoading={!at.ready}
                  headFrame={AskCardHeadFrame}
                  head={{
                    ...head,
                    actions: {
                      ...head.actions,
                      onShowInDocument: at.ready && at.showsDocument ? at.skipToBlock : undefined,
                    },
                  }}
                  initialThread={read.data}
                  key={ask.id}
                  markRead
                  threadOn={threadOwner(thread)}
                  threadSaysItsRead
                  unread={unreadWrites(thread, read.data?.replies ?? [])}
                  variant="full"
                />
              </HeadedQuestion>
            </HeadedThread>
          )}
          askHead={head}
          artifactId={ask.block_artifact.id}
          blockId={ask.block_id}
          body="ask"
          frame={frame}
          hostedBlockId={ask.block_id}
          issueKey={ask.issue_key}
          loadingName={thread.document?.name ?? "the document"}
          thread={thread}
        />
      </KeptPaneFocus>
    );
  }
  return (
    <KeptPaneFocus item={thread.thread_id}>
      <ListedReadContext value={listed}>
        <ThreadBodyPane
          askHead={head}
          body="ask"
          carded={listed.data !== undefined}
          frame={frame}
          quote={false}
          thread={thread}
        />
      </ListedReadContext>
    </KeptPaneFocus>
  );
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
          children: (
            <ColumnThread value={true}>
              <ThreadBody thread={thread} turnActions={turnActions} />
            </ColumnThread>
          ),
          markId: anchor.mark_id,
        }}
        around={(document, at) => (
          <PaneCard>
            <ThreadPaneHead
              sectionBlockId={row.document === undefined ? undefined : at.sectionBlockId}
              thread={row}
            />
            <div className="px-4 pt-3 pb-4 max-md:px-3">
              <div className="relative">
                <HeadedThread value={row}>
                  <SubjectHeading />
                </HeadedThread>
              </div>
              <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread: row })} />
              {document}
            </div>
          </PaneCard>
        )}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        body="document"
        issueKey={row.issue?.key ?? null}
        loadingName={
          row.document?.name ??
          (row.issue === undefined ? "the document" : `${row.issue.key}'s document`)
        }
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
