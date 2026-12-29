import { useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { type ComparedRead, comparedTexts, isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Artifact, AskApproval, InboxRow } from "../../api/types";
import { dsGhostControl } from "../../components/design-controls";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import type { AskAnswered } from "../ask-body/ask-writes";
import { CHANGED_BLOCK_CLASS, changeCount, REMOVED_BLOCK_CLASS } from "../doc/change-marks";
import { documentPlace } from "../doc/document-define";
import { liveTextQueryOptions, ownerAsksQueryOptions } from "../doc/ProofDocument";
import { putTheBoxAt } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { type ServedAsk, servedAskOfBlock } from "../doc/typed-block-drawing";
import { VersionView } from "../doc/VersionView";
import { useAgentText } from "../refs/AgentName";
import { useLoadedEngine } from "../refs/parsed-references";
import { ApprovalDocumentFloor } from "./ApprovalDocumentFloor";
import {
  ApprovalRequestReview,
  HeldApprove,
  RequestAwaits,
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
import { ApprovalLines, askPagePath } from "./ReadingPaneHead";
import { ReadingViewSlotsContext } from "./reading-view-slots";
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

function columnHead({ ask, viewer }: PaneFlowProps) {
  return {
    issue: { elementTiming: "inbox-content" },
    actions: {
      assigns: true,
      openPage: askPagePath(ask),
      snoozes: true,
      unassigned: isUnassigned({ ask, kind: "ask" }),
      viewer,
    },
  };
}

function ApprovalFoot({
  artifact,
  ask,
  held,
  note,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  held: boolean;
  note: () => string;
  onAnswered: AskAnswered;
}): ReactNode {
  const documents = useRequestDocuments(ask.approval, true);
  return (
    <ApprovalRequestReview
      artifact={artifact}
      ask={ask}
      documents={documents}
      held={held}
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
}): ((foot: { held: boolean; note: () => string }) => ReactNode) | undefined {
  if (artifact === undefined || ask.approval === undefined) return undefined;
  return ({ held, note }) => (
    <ApprovalFoot artifact={artifact} ask={ask} held={held} note={note} onAnswered={onAnswered} />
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
    <PaneFrame card head={null}>
      <QuestionCard {...flow} />
    </PaneFrame>
  );
}

const MARKED_CHANGES = `.${CHANGED_BLOCK_CLASS}, .${REMOVED_BLOCK_CLASS}`;

type ChangeReading = number | "failed" | "reading";

function useChangeReading(baseline: ComparedRead, version: ComparedRead): ChangeReading {
  const { engine, failed } = useLoadedEngine();
  const before = isText(baseline.data) ? baseline.data : undefined;
  const after = isText(version.data) ? version.data : undefined;
  const counted = useMemo(
    () =>
      engine === undefined || before === undefined || after === undefined
        ? undefined
        : changeCount(
            engine,
            { markdown: before.markdown, tree: before.markdown_tree },
            { markdown: after.markdown, tree: after.markdown_tree }
          ),
    [after, before, engine]
  );
  const compared = comparedTexts(baseline, version);
  if (failed || compared === "failed") return "failed";
  if (compared === "loading" || engine === undefined) return "reading";
  return counted ?? "failed";
}

function useMarkedBlocks(content: RefObject<HTMLDivElement | null>, of: string): number {
  const [marked, setMarked] = useState({ count: 0, of });
  useEffect(() => {
    const drawn = content.current;
    if (drawn === null) {
      return;
    }
    const read = () => {
      const count = drawn.querySelectorAll(MARKED_CHANGES).length;
      setMarked((was) => (was.count === count && was.of === of ? was : { count, of }));
    };
    read();
    const watching = new MutationObserver(read);
    watching.observe(drawn, {
      attributeFilter: ["class"],
      attributes: true,
      childList: true,
      subtree: true,
    });
    return () => watching.disconnect();
  }, [content, of]);
  return marked.of === of ? marked.count : 0;
}

function MarkingLine({
  approved,
  changes,
  name,
  onNextChange,
  version,
}: {
  approved: AskApproval["approved"];
  changes: ChangeReading;
  name: string;
  onNextChange: (() => void) | undefined;
  version: number;
}): ReactNode {
  const agentText = useAgentText(approved?.by);
  const since = `since v${approved?.version}`;
  const counted =
    changes === "reading"
      ? `reading the changes ${since}`
      : changes === "failed"
        ? `could not read the changes ${since}`
        : `${changes} ${changes === 1 ? "change" : "changes"} ${since}`;
  return (
    <p
      className={`mb-2 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurface}`}
      data-approval-marking=""
    >
      {approved === undefined || approved === null
        ? `No change is marked: no earlier version of ${name} was approved`
        : `${name} v${version}: ${
            approved.by === undefined || approved.by === null
              ? counted
              : `${counted}, which ${agentText.label(approved.by)} approved`
          }`}
      {onNextChange === undefined ? null : (
        <button className={dsGhostControl} onClick={onNextChange} type="button">
          Next change
        </button>
      )}
    </p>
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
  const onPhone = useContext(ReadingViewSlotsContext) !== null;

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

  const askId = ask.id;
  const marked = useMarkedBlocks(content, askId);
  const changes = useChangeReading(baselineQuery, versionQuery);

  const nextChange = useCallback(() => {
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null) {
      return;
    }
    if (nextChangeAt.current.askId !== askId) {
      nextChangeAt.current = { askId, at: 0 };
    }
    const found = drawn.querySelectorAll(MARKED_CHANGES);
    const block = found[nextChangeAt.current.at % found.length];
    if (block === undefined) {
      return;
    }
    nextChangeAt.current = { askId, at: (nextChangeAt.current.at + 1) % found.length };
    scrollElementToTop(block, column);
  }, [askId]);

  const offersNextChange = typeof changes === "number" && changes > 0 && marked > 0;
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
    <PaneFrame card content={content} head={null} scroller={scroller}>
      <AskCard
        approvalFoot={
          artifact === undefined && !failed
            ? () => <HeldApprove />
            : approvalFoot({ artifact, ask, onAnswered })
        }
        approvalState={
          <ApprovalLines
            after={
              failed || documents.length === 0 ? null : (
                <RequestDocumentList documents={documents} />
              )
            }
            afterDocument={approval.artifact_id}
            gate={gate}
          />
        }
        ask={ask}
        documents={
          failed ? undefined : (
            <div data-inbox-approval-content="">
              <ApprovalDocumentFloor per={ask.id} settled={drawn}>
                {onPhone && documents.length > 1 ? (
                  <div className="mb-3 flex flex-wrap empty:hidden">
                    <RequestAwaits documents={documents} />
                  </div>
                ) : null}
                {opening ? (
                  <div className="min-h-[calc(24rem+3.5rem)]">
                    <LoadingSkeleton label={`Opening ${approval.name}`} />
                  </div>
                ) : (
                  <>
                    <MarkingLine
                      approved={approval.approved}
                      changes={changes}
                      name={approval.name}
                      onNextChange={offersNextChange ? nextChange : undefined}
                      version={latestVersion}
                    />
                    <VersionView
                      artifactId={artifact.id}
                      asks={[]}
                      changeBaseline={changeBaseline}
                      createdAt={
                        (artifact.versions ?? []).find(
                          (version) => version.number === latestVersion
                        )?.created_at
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
              </ApprovalDocumentFloor>
            </div>
          )
        }
        head={{
          ...head,
          actions: { ...head.actions, onNextChange: offersNextChange ? nextChange : undefined },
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
        const head = columnHead({ ask, onAnswered, viewer });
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
            key={ask.id}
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
