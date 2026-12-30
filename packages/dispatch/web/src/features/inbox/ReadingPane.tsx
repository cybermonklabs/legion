import { type MutationKey, type QueryClient, useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { artifactVersionKey, isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { ArtifactVersionContent, AskApproval, InboxRow } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { useSending } from "../../hooks/useSending";
import { borderDefault } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import { type AskAnswered, getAskThread } from "../ask-body/ask-writes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { CHANGED_BLOCK_CLASS } from "../doc/change-marks";
import { documentPlace } from "../doc/document-define";
import { approvalDocuments } from "../doc/form-refusals";
import { liveTextQueryOptions, ownerAsksQueryOptions } from "../doc/ProofDocument";
import { putTheBoxAt } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { type ServedAsk, servedAskOfBlock } from "../doc/typed-block-drawing";
import { VersionView } from "../doc/VersionView";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { useThreadOrder } from "../threads/thread-order";
import {
  RequestAwaits,
  requestDocumentsApproved,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskThread, askUploadOwner } from "./AskThread";
import { isDecisionAsk } from "./ask-decision";
import { AnsweredPane } from "./DonePane";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { type InboxListRow, rowId } from "./list-row";
import {
  artifactQueryOptions,
  DocumentPane,
  PaneFrame,
  useSettledOnDocument,
} from "./PaneDocument";
import { holdSection, type SectionHold } from "./pane-placement";
import { ReadingPaneHead } from "./ReadingPaneHead";
import { PANE_APPROVAL_REVISION, PANE_APPROVAL_VERSION } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { ThreadPane } from "./ThreadPane";
import { useAskThreadRead } from "./useAskThreadRead";

type PaneSubject =
  | { kind: "approval"; approval: AskApproval; artifactId: string }
  | { kind: "decision"; artifactId: string; blockId: string }
  | { kind: "card" };

function subjectOf(ask: InboxRow): PaneSubject {
  if (ask.kind === "approval" && ask.approval !== undefined) {
    return { approval: ask.approval, artifactId: ask.approval.artifact_id, kind: "approval" };
  }
  if (isDecisionAsk(ask)) {
    return { artifactId: ask.block_artifact.id, blockId: ask.block_id, kind: "decision" };
  }
  return { kind: "card" };
}

export interface ReadingPaneProps {
  onAnswered: AskAnswered;
  openTiming?: InboxOpenTiming | undefined;
  row: InboxListRow;
  viewer: string | undefined;
}

interface PaneFlowProps {
  ask: InboxRow;
  onAnswered: AskAnswered;
  viewer: string | undefined;
}

function QuestionCard({ ask, onAnswered }: Pick<PaneFlowProps, "ask" | "onAnswered">): ReactNode {
  return (
    <AskCard
      ask={ask}
      initialThread={{ ask, ...ask.thread }}
      key={ask.id}
      onAnswered={onAnswered}
      variant="full"
    />
  );
}

function CardBody({ ask, onAnswered, viewer }: PaneFlowProps): ReactNode {
  return (
    <PaneFrame
      head={
        <ReadingPaneHead
          artifact={undefined}
          ask={ask}
          key={ask.id}
          onAnswered={onAnswered}
          onNextChange={undefined}
          onSkipToAnswer={undefined}
          sectionBlockId={undefined}
          viewer={viewer}
        />
      }
    >
      <QuestionCard ask={ask} onAnswered={onAnswered} />
    </PaneFrame>
  );
}

function useMarkedBlocks(content: RefObject<HTMLDivElement | null>): boolean {
  const [marked, setMarked] = useState(false);
  useEffect(() => {
    const drawn = content.current;
    if (drawn === null) {
      return;
    }
    const read = () => setMarked(drawn.querySelector(`.${CHANGED_BLOCK_CLASS}`) !== null);
    read();
    const watching = new MutationObserver(read);
    watching.observe(drawn, {
      attributeFilter: ["class"],
      attributes: true,
      childList: true,
      subtree: true,
    });
    return () => watching.disconnect();
  }, [content]);
  return marked;
}

export function ApprovalExchange({ ask }: { ask: InboxRow }): ReactNode {
  const thread = useAskThreadRead({
    ask,
    getAskThread,
    initialThread: { ask, ...ask.thread },
  });
  const [order] = useThreadOrder();
  const threadAsk = thread.data?.ask;
  const current = threadAsk !== undefined && threadAsk.state !== "open" ? threadAsk : ask;
  const exchangeId = useId();
  const quoteKey = useMemo<MutationKey>(
    () => ["ask-reply-quote", current.id, exchangeId],
    [current.id, exchangeId]
  );
  const { sending } = useSending(["ask-reply", current.id]);
  const quoteRef = useQuoteTargetRef(
    sending ? null : { quote: (blocks) => quoteInto(quoteKey, blocks) }
  );
  return (
    <div className={`mb-3 flow-root border-b pb-3 ${borderDefault}`}>
      <AskThread
        ask={current}
        embedded
        order={order}
        owner={ask.document}
        quote={{ key: quoteKey, ref: quoteRef }}
        repliesWhileOpen
        thread={thread}
        uploadOwner={askUploadOwner(current, ask.document)}
      />
    </div>
  );
}

function requestedInboxVersion(ask: InboxRow, artifactId: string): number | undefined {
  return approvalDocuments(ask.approval).find((document) => document.artifact_id === artifactId)
    ?.version;
}

export function readInboxApprovalVersion(
  queryClient: QueryClient,
  ask: InboxRow
): number | undefined {
  const id = ask.approval?.artifact_id;
  if (id === undefined) return undefined;
  const artifact = queryClient.getQueryData(artifactQueryOptions(id).queryKey);
  const latest =
    artifact === undefined ? undefined : versionsNewestFirst(artifact.versions)[0]?.number;
  if (latest === undefined || requestedInboxVersion(ask, id) !== latest) return undefined;
  const content = queryClient.getQueryData<ArtifactVersionContent>(artifactVersionKey(id, latest));
  return content === undefined ? undefined : latest;
}

function FloorHeld({
  children,
  per,
  revision,
  version,
}: {
  children: ReactNode;
  per: string;
  revision: string | null;
  version?: number;
}): ReactNode {
  // biome-ignore lint/correctness/useExhaustiveDependencies: `per` is what starts the floor afresh, and the ref reads nothing of it.
  const hold = useCallback(
    (box: HTMLDivElement | null) => {
      const drawn = box?.firstElementChild;
      if (box === null || drawn === null || drawn === undefined) {
        return;
      }
      let held = 0;
      let written = 0;
      let width = 0;
      let lowering = 0;
      const write = (floor: number) => {
        written = floor;
        box.style.minHeight = `${floor}px`;
      };
      const watching = new ResizeObserver(() => {
        const size = drawn.getBoundingClientRect();
        if (size.width !== width) {
          width = size.width;
          held = 0;
        }
        held = Math.max(held, size.height);
        cancelAnimationFrame(lowering);
        if (held >= written) {
          write(held);
        } else {
          const floor = held;
          lowering = requestAnimationFrame(() => write(floor));
        }
      });
      watching.observe(drawn);
      return () => {
        cancelAnimationFrame(lowering);
        watching.disconnect();
        box.style.minHeight = "";
      };
    },
    [per]
  );
  return (
    <div
      className="min-w-0"
      data-approval-held=""
      ref={hold}
      {...{ [PANE_APPROVAL_REVISION]: revision, [PANE_APPROVAL_VERSION]: version }}
    >
      <div>{children}</div>
    </div>
  );
}

function ApprovalBody({
  approval,
  artifactId,
  ask,
  onAnswered,
  viewer,
}: PaneFlowProps & { approval: AskApproval; artifactId: string }): ReactNode {
  const scroller = useRef<HTMLElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const nextChangeAt = useRef({ askId: ask.id, at: 0 });
  const hold = useRef<SectionHold | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);
  const approvedVersion = approval.approved?.version;

  const user = useQuery(whoAmIQuery()).data;
  const onPhone = useContext(ReadingViewSlotsContext) !== null;
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  const baselineQuery = useQuery({
    enabled: settled && approvedVersion !== undefined,
    queryFn: () => {
      if (approvedVersion === undefined) {
        throw new Error("A baseline read needs the approved version.");
      }
      return api.getArtifactVersion(artifactId, approvedVersion);
    },
    queryKey: artifactVersionKey(artifactId, approvedVersion),
  });

  const artifact = artifactQuery.data;
  const documents = useRequestDocuments(approval, artifact !== undefined);
  const baselineText = isText(baselineQuery.data) ? baselineQuery.data : undefined;
  const changeBaseline =
    baselineText === undefined
      ? undefined
      : { markdown: baselineText.markdown, tree: baselineText.markdown_tree };
  const latestVersion =
    artifact === undefined ? undefined : versionsNewestFirst(artifact.versions)[0]?.number;
  const failed = artifactQuery.isError || (artifact !== undefined && latestVersion === undefined);
  const versionQuery = useQuery({
    enabled: settled && latestVersion !== undefined,
    queryFn: () => {
      if (latestVersion === undefined) {
        throw new Error("A version read needs the latest version.");
      }
      return api.getArtifactVersion(artifactId, latestVersion);
    },
    queryKey: artifactVersionKey(artifactId, latestVersion),
  });
  const issueKey = artifact?.issue_key ?? null;
  const readsAsks =
    settled &&
    artifact !== undefined &&
    isText(versionQuery.data) &&
    versionQuery.data.markdown.includes(":ask{");
  const asksQuery = useQuery({
    ...ownerAsksQueryOptions(artifactId, issueKey),
    enabled: readsAsks,
  });
  const liveTextQuery = useQuery({ ...liveTextQueryOptions(artifactId), enabled: readsAsks });
  const servedAsk = (blockId: string): ServedAsk | undefined =>
    servedAskOfBlock(asksQuery.data ?? [], liveTextQuery.data, artifactId, blockId);
  const opened = isText(versionQuery.data) ? ask.id : undefined;
  // biome-ignore lint/correctness/useExhaustiveDependencies: the request is what this effect is of; the hold it arms reads only the scroller's ref.
  useEffect(() => {
    const column = scroller.current;
    if (column === null) {
      return;
    }
    const held = holdSection(column);
    hold.current = held;
    return () => {
      held.release();
      hold.current = undefined;
    };
  }, [ask.id]);
  useEffect(() => {
    const column = scroller.current;
    const held = hold.current;
    if (opened === undefined || column === null || held?.writes() !== true) {
      return;
    }
    putTheBoxAt(column, 0);
    held.release();
  }, [opened]);

  const marked = useMarkedBlocks(content);

  const askId = ask.id;
  const nextChange = useCallback(() => {
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null) {
      return;
    }
    if (nextChangeAt.current.askId !== askId) {
      nextChangeAt.current = { askId, at: 0 };
    }
    const found = drawn.querySelectorAll(`.${CHANGED_BLOCK_CLASS}`);
    const block = found[nextChangeAt.current.at % found.length];
    if (block === undefined) {
      return;
    }
    nextChangeAt.current = { askId, at: (nextChangeAt.current.at + 1) % found.length };
    scrollElementToTop(block, column);
  }, [askId]);

  const body = (): ReactNode => {
    if (failed) {
      return <QuestionCard ask={ask} onAnswered={onAnswered} />;
    }
    const question = (
      <div
        className={`mb-3 border-b pb-3 ${borderDefault}`}
        data-inbox-approval-question={ask.id}
        data-testid="pane-approval-question"
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={ask.question}
          source={textSourceOf("ask", ask.id, ask.issue_key, ask.question_document)}
          surface="approval-ask-question"
          tree={ask.question_tree}
          wholeText
        />
      </div>
    );
    const opening =
      !settled ||
      artifact === undefined ||
      user === undefined ||
      latestVersion === undefined ||
      (approvedVersion !== undefined && baselineQuery.isPending);
    return (
      <>
        {question}
        <ApprovalExchange ask={ask} key={ask.id} />
        <FloorHeld
          per={ask.id}
          revision={ask.edited_at}
          version={
            !opening &&
            versionQuery.isSuccess &&
            latestVersion === requestedInboxVersion(ask, artifactId)
              ? latestVersion
              : undefined
          }
        >
          {opening ? (
            <LoadingSkeleton label={`Opening ${approval.name}`} />
          ) : (
            <>
              {onPhone ? (
                <div className="mb-3 flex flex-wrap empty:hidden">
                  {documents.length === 1 || requestDocumentsApproved(documents) ? (
                    <ApprovalChip artifact={artifact} size="compact" />
                  ) : (
                    <RequestAwaits documents={documents} />
                  )}
                </div>
              ) : null}
              <VersionView
                artifactId={artifact.id}
                asks={[]}
                changeBaseline={changeBaseline}
                createdAt={
                  (artifact.versions ?? []).find((version) => version.number === latestVersion)
                    ?.created_at
                }
                definePlace={documentPlace(artifact)}
                highlight={undefined}
                issueKey={artifact.issue_key}
                keyScope="inbox"
                owner={
                  artifact.issue_key === null
                    ? { project: artifact.project, slug: artifact.slug }
                    : undefined
                }
                servedAsk={servedAsk}
                version={latestVersion}
              />
            </>
          )}
        </FloorHeld>
      </>
    );
  };

  return (
    <PaneFrame
      content={content}
      head={
        <ReadingPaneHead
          artifact={artifact}
          ask={ask}
          key={ask.id}
          onAnswered={onAnswered}
          onNextChange={marked ? nextChange : undefined}
          onSkipToAnswer={undefined}
          sectionBlockId={undefined}
          viewer={viewer}
        />
      }
      scroller={scroller}
    >
      {body()}
    </PaneFrame>
  );
}

function DecisionBody({
  artifactId,
  ask,
  blockId,
  onAnswered,
  viewer,
}: PaneFlowProps & { artifactId: string; blockId: string }): ReactNode {
  return (
    <DocumentPane
      anchoredThread={undefined}
      artifactId={artifactId}
      blockId={blockId}
      fallback={<QuestionCard ask={ask} onAnswered={onAnswered} />}
      head={(document) => (
        <ReadingPaneHead
          artifact={document.artifact}
          ask={ask}
          key={ask.id}
          onAnswered={onAnswered}
          onNextChange={undefined}
          onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}
          sectionBlockId={document.sectionBlockId}
          viewer={viewer}
        />
      )}
      issueKey={ask.issue_key}
      item={ask.id}
      loadingName={ask.approval?.name ?? ask.document?.name ?? "the document"}
      onAskAnswered={onAnswered}
    />
  );
}

export const ReadingPane = memo(function ReadingPane({
  onAnswered,
  openTiming,
  row,
  viewer,
}: ReadingPaneProps): ReactNode {
  useInboxOpenResult(openTiming, row.kind === "ask" ? row.ask : undefined, rowId(row), "ask");
  if (row.kind === "thread") {
    return (
      <InboxOpenContext value={openTiming}>
        <ThreadPane thread={row.thread} />
      </InboxOpenContext>
    );
  }
  if (row.kind === "answered") {
    return <AnsweredPane answered={row.answered} />;
  }
  const ask = row.ask;
  const subject = subjectOf(ask);
  const flow = { ask, onAnswered, viewer };
  if (subject.kind === "approval") {
    return <ApprovalBody {...flow} approval={subject.approval} artifactId={subject.artifactId} />;
  }
  if (subject.kind === "decision") {
    return <DecisionBody {...flow} artifactId={subject.artifactId} blockId={subject.blockId} />;
  }
  return <CardBody {...flow} />;
});
