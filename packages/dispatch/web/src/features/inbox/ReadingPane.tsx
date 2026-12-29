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
import { QueryError } from "../../components/QueryError";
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
import { DOCUMENT_READ_FAILED, DocumentTabs, VersionControl } from "./ApprovalDocumentPicks";
import {
  ApprovalRequestReview,
  HeldApprove,
  RequestAwaits,
  type RequestDocument,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { useBlockQuestionHeld } from "./block-question";
import { AnsweredPane } from "./DonePane";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { type InboxListRow, rowApprovalGate, rowId } from "./list-row";
import {
  artifactQueryOptions,
  DocumentLoading,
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
    <PaneFrame head={null}>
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
  if (failed) return "failed";
  if (before === undefined || after === undefined) {
    return comparedTexts(baseline, version) === "failed" ? "failed" : "reading";
  }
  return engine === undefined ? "reading" : (counted ?? "failed");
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

type MarkedAgainst = { by?: NonNullable<AskApproval["approved"]>["by"]; version: number };

function MarkingLine({
  approved,
  changes,
  name,
  onNextChange,
  version,
}: {
  approved: MarkedAgainst | null | undefined;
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
        // biome-ignore lint/plugin/native-control: Next change in the card's ghost control (dsGhostControl: 8 px inset, 28 px tall, 36 px on touch); the design Button draws a 12 px inset and a border and takes no className, so it cannot draw it unchanged
        <button className={dsGhostControl} onClick={onNextChange} type="button">
          Next change
        </button>
      )}
    </p>
  );
}

function documentToOpen(documents: readonly RequestDocument[], lead: string): string | undefined {
  for (const { document, state } of documents) {
    if (state === "pending") return undefined;
    if (state !== "approved") return document.artifact_id;
  }
  return lead;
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
  const nextChangeAt = useRef({ at: 0, of: "" });
  const hold = useRef<SectionHold | undefined>(undefined);
  const [asked, setAsked] = useState<
    { artifactId: string; askId: string; version?: number } | undefined
  >(undefined);
  const askedHere = asked?.askId === ask.id ? asked : undefined;
  const leadSettled = useSettledOnDocument(artifactId);
  const onPhone = useContext(ReadingViewSlotsContext) !== null;

  const user = useQuery(whoAmIQuery()).data;
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: leadSettled });
  const artifact = artifactQuery.data;
  const documents = useRequestDocuments(approval, artifact !== undefined);
  const opensOn = askedHere === undefined ? documentToOpen(documents, artifactId) : undefined;
  if (opensOn !== undefined) setAsked({ artifactId: opensOn, askId: ask.id });
  const shownId = askedHere?.artifactId ?? artifactId;
  const settled = useSettledOnDocument(shownId) && askedHere !== undefined;
  const shownQuery = useQuery({ ...artifactQueryOptions(shownId), enabled: settled });
  const shownArtifact = shownQuery.data;
  const shownVersions =
    shownArtifact === undefined ? [] : versionsNewestFirst(shownArtifact.versions);
  const latestVersion = shownVersions[0]?.number;
  const shownVersion = askedHere?.version ?? latestVersion;
  const shownMark: MarkedAgainst | null | undefined =
    shownId === artifactId
      ? approval.approved
      : shownArtifact?.approval?.state === "approved" &&
          typeof shownArtifact.approval.version === "number"
        ? { version: shownArtifact.approval.version }
        : undefined;
  const approvedVersion = shownMark?.version;
  const baselineQuery = useQuery({
    enabled: settled && approvedVersion !== undefined,
    queryFn: () => {
      if (approvedVersion === undefined) {
        throw new Error("A baseline read needs the approved version.");
      }
      return api.getArtifactVersion(shownId, approvedVersion);
    },
    queryKey: ["artifact", shownId, "version", approvedVersion],
  });

  const baselineText = isText(baselineQuery.data) ? baselineQuery.data : undefined;
  const changeBaseline =
    baselineText === undefined
      ? undefined
      : { markdown: baselineText.markdown, tree: baselineText.markdown_tree };
  const leadVersion =
    artifact === undefined ? undefined : versionsNewestFirst(artifact.versions)[0]?.number;
  const failed = artifact === undefined ? artifactQuery.isError : leadVersion === undefined;
  const versionQuery = useQuery({
    enabled: settled && shownVersion !== undefined,
    queryFn: () => {
      if (shownVersion === undefined) {
        throw new Error("A version read needs the version to read.");
      }
      return api.getArtifactVersion(shownId, shownVersion);
    },
    queryKey: ["artifact", shownId, "version", shownVersion],
  });
  const documentFailed =
    shownQuery.isError ||
    versionQuery.isError ||
    (shownArtifact !== undefined && latestVersion === undefined);
  const issueKey = shownArtifact?.issue_key ?? null;
  const readsAsks =
    settled &&
    shownArtifact !== undefined &&
    isText(versionQuery.data) &&
    versionQuery.data.markdown.includes(":ask{");
  const asksQuery = useQuery({
    ...ownerAsksQueryOptions(shownId, issueKey),
    enabled: readsAsks,
  });
  const liveTextQuery = useQuery({ ...liveTextQueryOptions(shownId), enabled: readsAsks });
  const servedAsk = (blockId: string): ServedAsk | undefined =>
    servedAskOfBlock(asksQuery.data ?? [], liveTextQuery.data, shownId, blockId);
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

  const stepping = `${ask.id}:${shownId}:${shownVersion ?? ""}`;
  const marked = useMarkedBlocks(content, stepping);
  const changes = useChangeReading(baselineQuery, versionQuery);

  const nextChange = useCallback(() => {
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null) {
      return;
    }
    if (nextChangeAt.current.of !== stepping) {
      nextChangeAt.current = { at: 0, of: stepping };
    }
    const found = drawn.querySelectorAll(MARKED_CHANGES);
    const block = found[nextChangeAt.current.at % found.length];
    if (block === undefined) {
      return;
    }
    nextChangeAt.current = { at: (nextChangeAt.current.at + 1) % found.length, of: stepping };
    scrollElementToTop(block, column);
  }, [stepping]);

  const offersNextChange = typeof changes === "number" && changes > 0 && marked > 0;
  const gate = rowApprovalGate({ ask, kind: "ask" });
  const opening =
    !settled ||
    shownArtifact === undefined ||
    user === undefined ||
    shownVersion === undefined ||
    (approvedVersion !== undefined && baselineQuery.isPending);
  const drawn = !opening && isText(versionQuery.data);
  const shownName =
    documents.find(({ document }) => document.artifact_id === shownId)?.document.name ??
    approval.name;
  const head = columnHead({ ask, onAnswered, viewer });
  const awaitsDecision = documents.some(({ state }) => state !== "approved");

  return (
    <PaneFrame content={content} head={null} scroller={scroller}>
      <AskCard
        approvalAwaits={awaitsDecision}
        approvalFoot={
          artifact === undefined && !failed
            ? () => <HeldApprove />
            : approvalFoot({ artifact, ask, onAnswered })
        }
        approvalState={
          <ApprovalLines
            afterDocument={approval.artifact_id}
            documents={failed ? undefined : documents}
            gate={gate}
          />
        }
        ask={ask}
        documentLink={failed}
        documents={
          <div data-inbox-approval-content="">
            <ApprovalDocumentFloor per={ask.id} settled={drawn || documentFailed}>
              {onPhone && documents.length > 1 ? (
                <div className="mb-3 flex flex-wrap empty:hidden">
                  <RequestAwaits documents={documents} />
                </div>
              ) : null}
              <DocumentTabs
                documents={documents.map(({ document }) => document)}
                onPick={(picking) => setAsked({ artifactId: picking, askId: ask.id })}
                shown={shownId}
              />
              {shownVersion === undefined ? null : (
                <VersionControl
                  onPick={(picked) =>
                    setAsked({ artifactId: shownId, askId: ask.id, version: picked })
                  }
                  shown={shownVersion}
                  versions={shownVersions}
                />
              )}
              {documentFailed ? (
                <QueryError
                  message={DOCUMENT_READ_FAILED}
                  onRetry={() => {
                    if (shownQuery.isError || latestVersion === undefined) {
                      void shownQuery.refetch();
                    }
                    if (versionQuery.isError) void versionQuery.refetch();
                  }}
                  retrying={shownQuery.isFetching || versionQuery.isFetching}
                />
              ) : null}
              {documentFailed && !drawn ? null : opening ? (
                <div className="min-h-[calc(24rem+3.5rem)]">
                  <LoadingSkeleton label={`Opening ${shownName}`} />
                </div>
              ) : (
                <>
                  <MarkingLine
                    approved={shownMark}
                    changes={changes}
                    name={shownName}
                    onNextChange={offersNextChange ? nextChange : undefined}
                    version={shownVersion}
                  />
                  <VersionView
                    artifactId={shownArtifact.id}
                    asks={[]}
                    changeBaseline={changeBaseline}
                    createdAt={
                      (shownArtifact.versions ?? []).find(
                        (version) => version.number === shownVersion
                      )?.created_at
                    }
                    definePlace={documentPlace(shownArtifact)}
                    highlight={undefined}
                    issueKey={shownArtifact.issue_key}
                    key={`${shownArtifact.id}:${shownVersion}`}
                    keyScope="inbox"
                    owner={
                      shownArtifact.issue_key === null
                        ? { project: shownArtifact.project, slug: shownArtifact.slug }
                        : undefined
                    }
                    servedAsk={servedAsk}
                    version={shownVersion}
                  />
                </>
              )}
            </ApprovalDocumentFloor>
          </div>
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
  const wordingHeld = useBlockQuestionHeld(ask);
  const loadingName = ask.approval?.name ?? ask.document?.name ?? "the document";
  return (
    <DocumentPane
      anchoredThread={undefined}
      around={(document, at) => {
        const head = columnHead({ ask, onAnswered, viewer });
        return (
          <AskCard
            approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
            ask={ask}
            documentLoading={!at.ready || wordingHeld}
            documentPanel={
              at.ready && wordingHeld ? <DocumentLoading name={loadingName} /> : document
            }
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
      loadingName={loadingName}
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
  return subject.kind === "approval" ? (
    <ApprovalBody {...flow} approval={subject.approval} artifactId={subject.artifactId} />
  ) : subject.kind === "decision" ? (
    <DecisionBody {...flow} artifactId={subject.artifactId} blockId={subject.blockId} />
  ) : (
    <CardBody {...flow} />
  );
});
