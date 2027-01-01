import { Button } from "@legion/design/ui";
import { hashKey, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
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
  useSyncExternalStore,
} from "react";
import { type ComparedRead, comparedTexts, isText } from "../../api/artifact-version";
import { api, errorWorthRetry, isReadRefusal } from "../../api/client";
import { artifactQueryOptions, artifactReviewsQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, ArtifactReview, AskApproval, AskRead, InboxRow } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { StripMeasure } from "../../components/strip-measure";
import { pagePaneBg } from "../../theme/classes";
import { pageMutedText } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import type { ApprovalFootPress } from "../ask-body/AskBody";
import type { AskAnswered } from "../ask-body/ask-writes";
import { CHANGED_BLOCK_CLASS, changeCount, REMOVED_BLOCK_CLASS } from "../doc/change-marks";
import { documentPlace } from "../doc/document-define";
import { useDocumentQuoteReply } from "../doc/document-quote";
import { liveTextQueryOptions } from "../doc/live-text";
import { ownerAsksQueryOptions } from "../doc/ProofDocument";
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
  RequestAwaits,
  type RequestDocument,
  requestAwaitsDecision,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { AskCard, type AskCardHead } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { isDecisionAsk } from "./ask-decision";
import { useBlockQuestionHeld } from "./block-question";
import { AnsweredPane } from "./DonePane";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { askPagePath, type InboxListRow, rowApprovalGate, rowId } from "./list-row";
import { DocumentLoading, DocumentPane, PaneFrame, useSettledOnDocument } from "./PaneDocument";
import { holdSection, type SectionHold } from "./pane-placement";
import { ApprovalLines, waitingRequestLead } from "./ReadingPaneHead";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { isUnassigned } from "./sections";
import { ThreadPane } from "./ThreadPane";
import { editedAfter } from "./version-hold";

type PaneSubject =
  | { kind: "approval"; approval: AskApproval }
  | { kind: "decision"; artifactId: string; blockId: string }
  | { kind: "card" };

function subjectOf(ask: InboxRow): PaneSubject {
  if (ask.kind === "approval" && ask.approval !== undefined) {
    return { approval: ask.approval, kind: "approval" };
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

function columnHead({ ask, viewer }: Pick<PaneFlowProps, "ask" | "viewer">): AskCardHead {
  const askPage = askPagePath(ask);
  return {
    issue: { elementTiming: "inbox-content", to: askPage },
    actions: {
      assigns: true,
      openPage: askPage,
      snoozes: true,
      unassigned: isUnassigned({ ask, kind: "ask" }),
      viewer,
    },
  };
}

function ApprovalFoot({
  artifact,
  ask,
  onAnswered,
  refusal,
  versionHeld,
  ...press
}: ApprovalFootPress & {
  artifact: Artifact | undefined;
  ask: InboxRow;
  onAnswered: AskAnswered;
}): ReactNode {
  const documents = useRequestDocuments(ask, artifact !== undefined);
  return (
    <ApprovalRequestReview
      artifact={artifact}
      ask={ask}
      documents={documents}
      noteRefusal={refusal}
      onAnswered={onAnswered}
      versionHeld={versionHeld}
      {...press}
    />
  );
}

function questionCard({ ask, onAnswered, viewer }: PaneFlowProps): ReactNode {
  return (
    <AskCard
      approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
      ask={ask}
      headFrame={AskCardHeadFrame}
      head={columnHead({ ask, viewer })}
      initialThread={{ ask, ...ask.thread }}
      key={ask.id}
      onAnswered={onAnswered}
      variant="full"
    />
  );
}

function CardBody(flow: PaneFlowProps): ReactNode {
  return <PaneFrame>{questionCard(flow)}</PaneFrame>;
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

type ApprovedMark =
  | { readonly approved: MarkedAgainst | undefined; readonly read: "settled" }
  | { readonly read: "reading" }
  | {
      readonly error: unknown;
      readonly read: "failed";
      readonly retry: () => void;
      readonly retrying: boolean;
    };

function markedWords(
  name: string,
  version: number,
  mark: ApprovedMark,
  counted: (approved: MarkedAgainst) => string
): string {
  const named = `${name} v${version}`;
  if (mark.read === "failed") return `${named}: could not read which version was approved`;
  if (mark.read === "reading") return `${named}: reading which version was approved`;
  const { approved } = mark;
  return approved === undefined
    ? `No change is marked: no earlier version of ${name} was approved`
    : `${named}: ${counted(approved)}`;
}

const NEXT_CHANGE = "Next change";

function MarkingLine({
  changes,
  mark,
  name,
  onNextChange,
  version,
}: {
  changes: ChangeReading;
  mark: ApprovedMark;
  name: string;
  onNextChange: (() => void) | undefined;
  version: number;
}): ReactNode {
  const by = mark.read === "settled" ? mark.approved?.by : undefined;
  const agentText = useAgentText(by);
  const counted = (approved: MarkedAgainst): string => {
    const older = version < approved.version;
    const [one, many, against] = older
      ? ["difference", "differences", `from v${approved.version}`]
      : ["change", "changes", `since v${approved.version}`];
    const count =
      changes === "reading"
        ? `reading the ${many} ${against}`
        : changes === "failed"
          ? `could not read the ${many} ${against}`
          : `${changes} ${changes === 1 ? one : many} ${against}`;
    return approved.by === undefined
      ? count
      : `${count}, which ${agentText.label(approved.by)} approved`;
  };
  if (mark.read === "failed") {
    return (
      <div className="mb-2" data-approval-marking="">
        <QueryError
          error={mark.error}
          message={markedWords(name, version, mark, counted)}
          onRetry={mark.retry}
          retrying={mark.retrying}
        />
      </div>
    );
  }
  const offered = onNextChange !== undefined;
  const against = mark.read === "settled" ? mark.approved?.version : undefined;
  const mayOffer = offered || (against !== undefined && against !== version);
  return (
    <p
      // biome-ignore lint/plugin/literal-style: the change line stands at z-[5], over the document's own positioned blocks and under the head's first line (z-10), whose menus must open over it
      className={`mb-2 flex items-center gap-x-2 text-xs ${pageMutedText} ${mayOffer ? "min-h-9 touch-floor:min-h-11" : ""} ${offered ? `sticky top-[var(--pane-head-line,0px)] z-[5] ${pagePaneBg}` : ""}`}
      data-approval-marking=""
      data-pane-stuck-line={offered ? "" : undefined}
    >
      <span className="min-w-0 break-words">{markedWords(name, version, mark, counted)}</span>
      {mayOffer ? (
        <span className="inline-grid shrink-0 *:col-start-1 *:row-start-1">
          <StripMeasure
            className="whitespace-nowrap border-x px-3 text-sm font-medium"
            text={NEXT_CHANGE}
          />
          {offered ? (
            <Button onClick={onNextChange} variant="ghost">
              {NEXT_CHANGE}
            </Button>
          ) : null}
        </span>
      ) : null}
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

interface ShownDocument {
  readonly artifact: Artifact;
  readonly version: number;
}

interface DrawnDocument extends ShownDocument {
  readonly askId: string;
  readonly opened: Readonly<Record<string, readonly number[]>>;
}

function namedVersion(
  documents: readonly RequestDocument[],
  artifactId: string
): number | undefined {
  return documents.find(({ document }) => document.artifact_id === artifactId)?.document.version;
}

function latestApproval(reviews: readonly ArtifactReview[]): MarkedAgainst | undefined {
  const review = reviews.find(({ kind, state }) => state === "approved" && kind === "person");
  return review === undefined ? undefined : { by: review.actor, version: review.version };
}

function useApprovedMark(
  approval: AskApproval,
  artifactId: string,
  artifact: Artifact | undefined,
  enabled: boolean
): ApprovedMark {
  const lead = artifactId === approval.artifact_id;
  const named = !lead && typeof artifact?.approval?.version === "number";
  const reviews = useQuery({ ...artifactReviewsQuery(artifactId), enabled: enabled && named });
  const read = reviews.data;
  if (lead) return { approved: approval.approved, read: "settled" };
  if (!named) return { approved: undefined, read: "settled" };
  if (read !== undefined) return { approved: latestApproval(read), read: "settled" };
  if (!reviews.isError) return { read: "reading" };
  return {
    error: reviews.error,
    read: "failed",
    retry: () => void reviews.refetch(),
    retrying: reviews.isFetching,
  };
}

function versionRead(artifactId: string, version: number | undefined, enabled: boolean) {
  return queryOptions({
    enabled: enabled && version !== undefined,
    queryFn: () => {
      if (version === undefined) {
        throw new Error("A version read needs the version to read.");
      }
      return api.getArtifactVersion(artifactId, version);
    },
    queryKey: ["artifact", artifactId, "version", version],
  });
}

function useNewestRow(listed: InboxRow): InboxRow {
  const queryClient = useQueryClient();
  const threadKey = useMemo(() => ["ask-thread", listed.id], [listed.id]);
  const subscribe = useCallback(
    (onChange: () => void) => {
      const threadHash = hashKey(threadKey);
      return queryClient.getQueryCache().subscribe(({ query }) => {
        if (query.queryHash === threadHash) onChange();
      });
    },
    [queryClient, threadKey]
  );
  const read = useSyncExternalStore(
    subscribe,
    () => queryClient.getQueryData<AskRead>(threadKey)?.ask
  );
  return useMemo(
    () =>
      read !== undefined && editedAfter(read.edited_at, listed.edited_at)
        ? { ...listed, ...read }
        : listed,
    [listed, read]
  );
}

function ApprovalBody({
  approval: listedApproval,
  ask: listed,
  onAnswered,
  viewer,
}: PaneFlowProps & { approval: AskApproval }): ReactNode {
  const ask = useNewestRow(listed);
  const approval = ask.approval ?? listedApproval;
  const artifactId = approval.artifact_id;
  const scroller = useRef<HTMLElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const nextChangeAt = useRef({ at: 0, of: "" });
  const hold = useRef<SectionHold | undefined>(undefined);
  const [asked, setAsked] = useState<
    { artifactId: string; askId: string; version?: number } | undefined
  >(undefined);
  const askedHere = asked?.askId === ask.id ? asked : undefined;
  const [drawn, setDrawn] = useState<DrawnDocument | undefined>(undefined);
  const drawnHere = drawn?.askId === ask.id ? drawn : undefined;
  const leadSettled = useSettledOnDocument(artifactId);
  const onPhone = useContext(ReadingViewSlotsContext) !== null;

  const user = useQuery(whoAmIQuery()).data;
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: leadSettled });
  const artifact = artifactQuery.data;
  const documents = useRequestDocuments(ask, artifact !== undefined);
  const opensOn = askedHere === undefined ? documentToOpen(documents, artifactId) : undefined;
  if (opensOn !== undefined) setAsked({ artifactId: opensOn, askId: ask.id });
  const pickedId = askedHere?.artifactId ?? artifactId;
  const settled = useSettledOnDocument(pickedId) && askedHere !== undefined;
  const pickedQuery = useQuery({ ...artifactQueryOptions(pickedId), enabled: settled });
  const picked = pickedQuery.data;
  const latestVersion =
    picked === undefined ? undefined : versionsNewestFirst(picked.versions)[0]?.number;
  const pickedVersion =
    askedHere?.version ??
    (picked === undefined ? undefined : (namedVersion(documents, pickedId) ?? latestVersion));
  const pickedMark = useApprovedMark(approval, pickedId, picked, settled);
  const pickedBaseline = pickedMark.read === "settled" ? pickedMark.approved?.version : undefined;
  const pickedBaselineQuery = useQuery(versionRead(pickedId, pickedBaseline, settled));
  const pickedVersionQuery = useQuery(versionRead(pickedId, pickedVersion, settled));
  const documentUnread =
    pickedQuery.isLoadingError || (pickedQuery.isError && isReadRefusal(pickedQuery.error));
  const versionUnread =
    pickedVersionQuery.isLoadingError ||
    (pickedVersionQuery.isError && isReadRefusal(pickedVersionQuery.error)) ||
    (pickedVersionQuery.isSuccess && !isText(pickedVersionQuery.data));
  const pickFailed =
    documentUnread || versionUnread || (picked !== undefined && latestVersion === undefined);
  const pickUnread = [
    ...(documentUnread || latestVersion === undefined ? [pickedQuery] : []),
    ...(versionUnread ? [pickedVersionQuery] : []),
  ];
  const pickReady =
    settled &&
    picked !== undefined &&
    user !== undefined &&
    pickedVersion !== undefined &&
    pickedMark.read !== "reading" &&
    (pickedBaseline === undefined || !pickedBaselineQuery.isPending);
  const pickLanded = pickReady && isText(pickedVersionQuery.data);
  if (pickLanded && (drawnHere?.artifact !== picked || drawnHere.version !== pickedVersion)) {
    setDrawn({
      artifact: picked,
      askId: ask.id,
      opened: {
        ...drawnHere?.opened,
        [picked.id]: [...new Set([...(drawnHere?.opened[picked.id] ?? []), pickedVersion])],
      },
      version: pickedVersion,
    });
  }
  const shown: ShownDocument | undefined =
    drawnHere ??
    (picked === undefined || pickedVersion === undefined
      ? undefined
      : { artifact: picked, version: pickedVersion });
  const drawsDocument = drawnHere !== undefined || (pickReady && !pickFailed);
  const reads = drawnHere !== undefined || settled;
  const shownId = shown?.artifact.id ?? pickedId;
  const shownArtifact = shown?.artifact;
  const shownVersion = shown?.version;
  const shownVersions =
    shownArtifact === undefined ? [] : versionsNewestFirst(shownArtifact.versions);
  const shownMark = useApprovedMark(approval, shownId, shownArtifact, reads);
  const approvedVersion = shownMark.read === "settled" ? shownMark.approved?.version : undefined;
  const baselineQuery = useQuery(versionRead(shownId, approvedVersion, reads));

  const baselineText = isText(baselineQuery.data) ? baselineQuery.data : undefined;
  const changeBaseline =
    baselineText === undefined
      ? undefined
      : { markdown: baselineText.markdown, tree: baselineText.markdown_tree };
  const leadVersion =
    artifact === undefined ? undefined : versionsNewestFirst(artifact.versions)[0]?.number;
  const failed = artifact === undefined ? artifactQuery.isError : leadVersion === undefined;
  const versionQuery = useQuery(versionRead(shownId, shownVersion, reads));
  const issueKey = shownArtifact?.issue_key ?? null;
  const readsAsks =
    reads &&
    shownArtifact !== undefined &&
    isText(versionQuery.data) &&
    versionQuery.data.markdown.includes(":ask{");
  const asksQuery = useQuery({
    ...ownerAsksQueryOptions(shownId, issueKey),
    enabled: readsAsks,
  });
  const liveTextQuery = useQuery({ ...liveTextQueryOptions(shownId), enabled: readsAsks });
  const [quoteRefusal, setQuoteRefusal] = useState<string>();
  const quoteReply = useDocumentQuoteReply(shownArtifact, false, shownVersion, setQuoteRefusal);
  const servedAsk = (blockId: string): ServedAsk | undefined =>
    servedAskOfBlock(asksQuery.data ?? [], liveTextQuery.data, shownId, blockId);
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
  const pickOut =
    drawnHere !== undefined &&
    !pickFailed &&
    (drawnHere.artifact.id !== pickedId || drawnHere.version !== pickedVersion);
  const nameOf = (id: string): string =>
    documents.find(({ document }) => document.artifact_id === id)?.document.name ?? approval.name;
  const shownName = nameOf(shownId);
  const pickedName = nameOf(pickedId);
  const head = columnHead({ ask, viewer });

  return (
    <PaneFrame content={content} scroller={scroller}>
      <AskCard
        approvalAwaits={requestAwaitsDecision(documents)}
        approvalFoot={
          artifact === undefined && failed
            ? undefined
            : (press) => (
                <ApprovalFoot artifact={artifact} ask={ask} onAnswered={onAnswered} {...press} />
              )
        }
        approvalRead={drawnHere}
        approvalState={
          <ApprovalLines
            afterDocument={approval.artifact_id}
            documents={failed ? undefined : documents}
            gate={gate}
            waitingLead={waitingRequestLead(ask, documents)}
          />
        }
        ask={ask}
        documentLink={failed}
        documents={
          <div data-inbox-approval-content="">
            <ApprovalDocumentFloor per={ask.id} settled={pickLanded || pickFailed}>
              {onPhone && documents.length > 1 ? (
                <div className="mb-3 flex flex-wrap">
                  <RequestAwaits documents={documents} />
                </div>
              ) : null}
              <DocumentTabs
                documents={documents.map(({ document }) => document)}
                onPick={(picking) =>
                  setAsked({
                    artifactId: picking,
                    askId: ask.id,
                    version:
                      picking === pickedId
                        ? askedHere?.version
                        : picking === shownId && shown?.version !== namedVersion(documents, shownId)
                          ? shown?.version
                          : undefined,
                  })
                }
                shown={shownId}
                shownVersion={shown?.version}
              />
              {shown === undefined ? null : (
                <VersionControl
                  named={namedVersion(documents, shown.artifact.id)}
                  onPick={(version) =>
                    setAsked({
                      artifactId: shown.artifact.id,
                      askId: ask.id,
                      version:
                        version === namedVersion(documents, shown.artifact.id)
                          ? undefined
                          : version,
                    })
                  }
                  shown={shown.version}
                  versions={shownVersions}
                />
              )}
              {pickFailed ? (
                <QueryError
                  error={errorWorthRetry(pickUnread.map((read) => read.error))}
                  message={documentUnread ? `Could not open ${pickedName}.` : DOCUMENT_READ_FAILED}
                  onRetry={() => Promise.all(pickUnread.map((read) => read.refetch()))}
                  retrying={pickedQuery.isFetching || pickedVersionQuery.isFetching}
                />
              ) : null}
              {!drawsDocument || shown === undefined ? (
                pickFailed ? null : (
                  <div className="min-h-[calc(24rem+3.5rem)]">
                    <LoadingSkeleton label={`Opening ${pickedName}`} />
                  </div>
                )
              ) : (
                <>
                  {pickOut ? <LoadingSkeleton label={`Opening ${pickedName}`} /> : null}
                  <MarkingLine
                    changes={changes}
                    mark={shownMark}
                    name={shownName}
                    onNextChange={offersNextChange ? nextChange : undefined}
                    version={shown.version}
                  />
                  {quoteRefusal === undefined ? null : <p role="status">{quoteRefusal}</p>}
                  <VersionView
                    artifactId={shown.artifact.id}
                    asks={[]}
                    changeBaseline={changeBaseline}
                    createdAt={
                      (shown.artifact.versions ?? []).find(
                        (version) => version.number === shown.version
                      )?.created_at
                    }
                    definePlace={documentPlace(shown.artifact)}
                    highlight={undefined}
                    issueKey={shown.artifact.issue_key}
                    keepsDrawnOnRefusal
                    key={`${shown.artifact.id}:${shown.version}`}
                    keyScope="inbox"
                    onQuoteReply={quoteReply}
                    owner={
                      shown.artifact.issue_key === null
                        ? { project: shown.artifact.project, slug: shown.artifact.slug }
                        : undefined
                    }
                    servedAsk={servedAsk}
                    version={shown.version}
                  />
                </>
              )}
            </ApprovalDocumentFloor>
          </div>
        }
        headFrame={AskCardHeadFrame}
        head={{
          ...head,
          actions: {
            ...head.actions,
            onNextChange: offersNextChange ? nextChange : undefined,
            shownDocument: shownId,
          },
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
        const head = columnHead({ ask, viewer });
        const drawn = at.ready && at.showsDocument && !wordingHeld;
        return (
          <AskCard
            approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
            ask={ask}
            documentLoading={!at.ready || wordingHeld}
            documentPanel={
              at.ready && wordingHeld ? <DocumentLoading name={loadingName} /> : document
            }
            headFrame={AskCardHeadFrame}
            head={{
              ...head,
              actions: {
                ...head.actions,
                onShowInDocument: drawn ? at.skipToBlock : undefined,
                onSkipToAnswer: drawn ? at.releasePlacement : undefined,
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
      fallback={questionCard({ ask, onAnswered, viewer })}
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
    <ApprovalBody {...flow} approval={subject.approval} />
  ) : subject.kind === "decision" ? (
    <DecisionBody {...flow} artifactId={subject.artifactId} blockId={subject.blockId} />
  ) : (
    <CardBody {...flow} />
  );
});
