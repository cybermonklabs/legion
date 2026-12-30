import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { unreadWrites } from "../threads/thread-layout";
import { ASK_CARD_FRAME, AskCard, type AskCardHead, type AskCardProps } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { useInboxAskRead, useInboxOpenResult } from "./inbox-open-timing";
import { rowApprovalGate, threadOwner } from "./list-row";
import { DocumentPane, PaneFrame } from "./PaneDocument";
import { PANE_FILL, PaneCardColumn, usePaneScroll } from "./pane-scroll";
import { ApprovalLines } from "./ReadingPaneHead";
import {
  ColumnThread,
  FramedThread,
  replyAskIssueHead,
  ThreadBody,
  ThreadFrameHead,
  type TurnActions,
} from "./ThreadBody";
import { ThreadPaneHead } from "./ThreadPaneHead";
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
      <ThreadBody
        approvalLines={body !== "ask"}
        askHead={askHead}
        openAtFirstUnread
        quote={quote}
        textChanged={textChanged}
        thread={thread}
        turnActions={turnActions}
      />
    </div>
  );
}

export interface AskThreadFrame {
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
    <PaneFrame after={frame?.after} head={null} label={frame?.label ?? "Selected thread"}>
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

export function AskThreadPane({
  frame,
  thread,
}: {
  frame?: AskThreadFrame;
  thread: MyReplyThreadRow;
}): ReactNode {
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const ask = read.data?.ask;
  const decision = ask !== undefined && isDecisionAsk(ask);
  const head: AskCardHead = {
    ...replyAskIssueHead(thread),
    actions: {
      assigns: ask?.state === "open",
      dismissThread: thread,
      openPage: thread.ref,
      oneQuestion: true,
      snoozes: true,
      viewer,
    },
  };
  useInboxOpenResult(
    open,
    read.isSuccess && decision && ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id,
    "ask"
  );
  if (decision) {
    const card = (
      place: Pick<AskCardProps, "decisionDocument" | "documentFailure">,
      skip?: () => void
    ) => (
      <AskCard
        {...place}
        approvalState={<ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />}
        ask={thread.document === undefined ? ask : { ...ask, document: thread.document }}
        head={{ ...head, actions: { ...head.actions, onSkipToAnswer: skip } }}
        initialThread={read.data}
        key={ask.id}
        markRead
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, read.data?.replies ?? [])}
        variant="full"
      />
    );
    return (
      <DocumentPane
        after={frame?.after}
        anchoredThread={undefined}
        around={(document, at) =>
          card(
            { decisionDocument: { drawn: document, slots: at.slots } },
            at.slots === undefined ? undefined : at.skipToBlock
          )
        }
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        fallback={(failure) => (
          <div className={PANE_FILL} data-inbox-pane-body="ask" data-inbox-pane-fallback="">
            {card({ documentFailure: failure })}
          </div>
        )}
        hosted
        issueKey={ask.issue_key}
        item={thread.thread_id}
        label={frame?.label ?? "Selected thread"}
        loadingName={thread.document?.name ?? "the document"}
        paneBody="ask"
      />
    );
  }
  return (
    <ThreadBodyPane
      askHead={head}
      body="ask"
      carded={ask !== undefined}
      frame={frame}
      quote={false}
      thread={thread}
    />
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
      <DocumentPane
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
              <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread: row })} />
              {document}
            </div>
          </PaneCard>
        )}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        fallback={() => (
          <ThreadPaneCard thread={row}>
            <ThreadBodyContent
              body="document"
              fallback
              quote
              thread={row}
              turnActions={turnActions}
            />
          </ThreadPaneCard>
        )}
        issueKey={row.issue?.key ?? null}
        item={row.thread_id}
        label="Selected thread"
        loadingName={
          row.document?.name ??
          (row.issue === undefined ? "the document" : `${row.issue.key}'s document`)
        }
        paneBody="document"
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
