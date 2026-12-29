import { useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Artifact, Ask, AskApproval, InboxRow } from "../../api/types";
import { dsGhostControl } from "../../components/design-controls";
import { Timestamp } from "../../components/list/age";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import { askApprovalPath } from "../ask-body/AskApprovalLink";
import type { AskAnswered } from "../ask-body/ask-writes";
import { CHANGED_BLOCK_CLASS } from "../doc/change-marks";
import { documentPlace } from "../doc/document-define";
import { liveTextQueryOptions, ownerAsksQueryOptions } from "../doc/ProofDocument";
import { putTheBoxAt } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { type ServedAsk, servedAskOfBlock } from "../doc/typed-block-drawing";
import { VersionView } from "../doc/VersionView";
import { useAgentText } from "../refs/AgentName";
import { ApprovalDocumentFloor } from "./ApprovalDocumentFloor";
import {
  ApprovalRequestReview,
  HeldApprove,
  RequestDocumentList,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { AnsweredPane } from "./DonePane";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { type InboxListRow, rowApprovalGate, rowId } from "./list-row";
import {
  artifactQueryOptions,
  DocumentPane,
  PaneFrame,
  useSettledOnDocument,
} from "./PaneDocument";
import { holdSection, type SectionHold } from "./pane-placement";
import { ApprovalLines, openPagePath } from "./ReadingPaneHead";
import { isUnassigned } from "./sections";
import { ThreadPane } from "./ThreadPane";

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

function columnHead({ ask, viewer }: PaneFlowProps, sectionBlockId?: string) {
  return {
    issue: { elementTiming: "inbox-content" },
    actions: {
      assigns: true,
      openPage: openPagePath(ask, sectionBlockId),
      snoozes: true,
      unassigned: isUnassigned({ ask, kind: "ask" }),
      viewer,
    },
  };
}

function ApprovalFoot({
  artifact,
  ask,
  note,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  note: () => string;
  onAnswered: AskAnswered;
}): ReactNode {
  const documents = useRequestDocuments(ask.approval, true);
  return (
    <ApprovalRequestReview
      artifact={artifact}
      ask={ask}
      documents={documents}
      look="foot"
      note={note}
      onAnswered={onAnswered}
    />
  );
}

function approvalFoot({
  artifact,
  ask,
  onAnswered,
}: {
  artifact: Artifact | undefined;
  ask: InboxRow;
  onAnswered: AskAnswered;
}): ((note: () => string) => ReactNode) | undefined {
  if (artifact === undefined || ask.approval === undefined) return undefined;
  return (note) => (
    <ApprovalFoot artifact={artifact} ask={ask} note={note} onAnswered={onAnswered} />
  );
}

function QuestionCard({ ask, onAnswered, viewer }: PaneFlowProps): ReactNode {
  return (
    <AskCard
      approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
      ask={ask}
      head={columnHead({ ask, onAnswered, viewer })}
      initialThread={{ ask, ...ask.thread }}
      key={ask.id}
      onAnswered={onAnswered}
      variant="full"
    />
  );
}

function CardBody(flow: PaneFlowProps): ReactNode {
  return (
    <PaneFrame dock={{ document: false }} head={null}>
      <QuestionCard {...flow} />
    </PaneFrame>
  );
}

function useMarkedBlocks(content: RefObject<HTMLDivElement | null>): number {
  const [marked, setMarked] = useState(0);
  useEffect(() => {
    const drawn = content.current;
    if (drawn === null) {
      return;
    }
    const read = () => setMarked(drawn.querySelectorAll(`.${CHANGED_BLOCK_CLASS}`).length);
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

/** What changed since the approved version, on the document's line; nothing where no version
 *  was approved before. */
function MarkingLine({
  approved,
  marked,
  onNextChange,
}: {
  approved: AskApproval["approved"];
  marked: number;
  onNextChange: (() => void) | undefined;
}): ReactNode {
  const agentText = useAgentText(approved?.by);
  if (approved === undefined || approved === null) return null;
  const changes = `${marked} ${marked === 1 ? "change" : "changes"} since v${approved.version}`;
  return (
    <>
      <span className={textMutedOnSurface} data-approval-marking="">
        {`· ${
          approved.by === undefined || approved.by === null
            ? changes
            : `${changes}, which ${agentText.label(approved.by)} approved`
        }`}
      </span>
      {onNextChange === undefined ? null : (
        <button className={dsGhostControl} onClick={onNextChange} type="button">
          Next change
        </button>
      )}
    </>
  );
}

/** PROTOTYPE: the request's document on one line beside its state: the name and version as the
 *  link that opens it, its age, and what changed since an approved version, if any. */
function DocumentLine({
  ask,
  createdAt,
  marking,
  name,
  version,
}: {
  ask: InboxRow;
  createdAt: string | undefined;
  marking: ReactNode;
  name: string;
  version: number;
}): ReactNode {
  const route = askApprovalPath(ask as Ask);
  return (
    <span
      className="flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs"
      data-dock-document-line=""
    >
      {route === undefined ? (
        <span className={`font-medium ${textSecondaryOnCanvas}`}>
          {name} v{version}
        </span>
      ) : (
        <Link className={`font-medium underline ${linkText} ${linkHoverText}`} to={route}>
          {name} v{version}
        </Link>
      )}
      {createdAt === undefined ? null : (
        <span className={textMutedOnCanvas}>
          {"· "}
          <Timestamp at={createdAt} />
        </span>
      )}
      {marking}
    </span>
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
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  const baselineQuery = useQuery({
    enabled: settled && approvedVersion !== undefined,
    queryFn: () => {
      if (approvedVersion === undefined) {
        throw new Error("A baseline read needs the approved version.");
      }
      return api.getArtifactVersion(artifactId, approvedVersion);
    },
    queryKey: ["artifact", artifactId, "version", approvedVersion],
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
    queryKey: ["artifact", artifactId, "version", latestVersion],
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

  const gate = rowApprovalGate({ ask, kind: "ask" });
  const opening =
    !settled ||
    artifact === undefined ||
    user === undefined ||
    latestVersion === undefined ||
    (approvedVersion !== undefined && baselineQuery.isPending);
  const drawn = !opening && isText(versionQuery.data);
  const head = columnHead({ ask, onAnswered, viewer });

  return (
    <PaneFrame content={content} dock={{ document: true }} head={null} scroller={scroller}>
      <AskCard
        approvalFoot={
          artifact === undefined && !failed
            ? () => <HeldApprove />
            : approvalFoot({ artifact, ask, onAnswered })
        }
        approvalState={
          <ApprovalLines
            after={
              failed || documents.length === 0 ? null : documents.length > 1 ? (
                <RequestDocumentList documents={documents} />
              ) : (
                <DocumentLine
                  ask={ask}
                  createdAt={
                    (artifact?.versions ?? []).find(
                      (version) => version.number === (latestVersion ?? approval.version)
                    )?.created_at
                  }
                  marking={
                    <MarkingLine
                      approved={approval.approved}
                      marked={marked}
                      onNextChange={marked > 0 ? nextChange : undefined}
                    />
                  }
                  name={approval.name}
                  version={latestVersion ?? approval.version}
                />
              )
            }
            gate={gate}
          />
        }
        ask={ask}
        documents={
          failed ? undefined : (
            <div data-inbox-approval-content="">
              <ApprovalDocumentFloor per={ask.id} settled={drawn}>
                {opening ? (
                  <div className="min-h-[calc(24rem+3.5rem)]">
                    <LoadingSkeleton label={`Opening ${approval.name}`} />
                  </div>
                ) : (
                  <VersionView
                    artifactId={artifact.id}
                    asks={[]}
                    changeBaseline={changeBaseline}
                    createdAt={
                      (artifact.versions ?? []).find((version) => version.number === latestVersion)
                        ?.created_at
                    }
                    heading={false}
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
                )}
              </ApprovalDocumentFloor>
            </div>
          )
        }
        head={{
          ...head,
          actions: { ...head.actions, onNextChange: marked > 0 ? nextChange : undefined },
        }}
        initialThread={{ ask, ...ask.thread }}
        key={ask.id}
        onAnswered={onAnswered}
        variant="full"
      />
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
      around={(document, at) => {
        const head = columnHead({ ask, onAnswered, viewer }, at.sectionBlockId);
        return (
          <AskCard
            approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
            ask={ask}
            documentLoading={!at.ready}
            documentPanel={document}
            head={{
              ...head,
              actions: {
                ...head.actions,
                onSkipToAnswer: at.showsDocument ? at.skipToBlock : undefined,
              },
            }}
            initialThread={{ ask, ...ask.thread }}
            onAnswered={onAnswered}
            variant="full"
          />
        );
      }}
      artifactId={artifactId}
      blockId={blockId}
      fallback={<QuestionCard ask={ask} onAnswered={onAnswered} viewer={viewer} />}
      hostedBlockId={blockId}
      issueKey={ask.issue_key}
      item={ask.id}
      loadingName={ask.approval?.name ?? ask.document?.name ?? "the document"}
      onAskAnswered={onAnswered}
      openAt="section"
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
  return subject.kind === "approval" ? (
    <ApprovalBody {...flow} approval={subject.approval} artifactId={subject.artifactId} />
  ) : subject.kind === "decision" ? (
    <DecisionBody {...flow} artifactId={subject.artifactId} blockId={subject.blockId} />
  ) : (
    <CardBody {...flow} />
  );
});
