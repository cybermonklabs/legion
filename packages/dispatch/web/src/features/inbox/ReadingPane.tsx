import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";

import { isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AskApproval, AskApprovalDocument, AskRead, InboxRow } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import {
  activeTabIndicatorBorder,
  activeTabIndicatorText,
  borderDefault,
  textMutedOnSurface,
} from "../../theme/classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import { getAskThread } from "../ask-body/ask-writes";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { CHANGED_BLOCK_CLASS } from "../doc/change-marks";
import { scrollElementToTop } from "../doc/scroll-block";
import { VersionView } from "../doc/VersionView";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { useThreadOrder } from "../threads/thread-order";
import { AskCard, type AskCardHead } from "./AskCard";
import { AskThread } from "./AskThread";
import { isDecisionAsk } from "./ask-decision";
import type { InboxListRow } from "./list-row";
import {
  artifactQueryOptions,
  DocumentPane,
  PaneFrame,
  useSettledOnDocument,
} from "./PaneDocument";
import { holdSection, type SectionHold } from "./pane-placement";
import { openPagePath, ReadingPaneHead } from "./ReadingPaneHead";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { ThreadPane } from "./ThreadPane";

/** What the selected question is, which is what the column shows. */
type PaneSubject =
  | { kind: "approval"; approval: AskApproval; artifactId: string }
  | { kind: "decision"; artifactId: string; blockId: string }
  | { kind: "card" };

/** An approval request is about its document's latest version; a question written as a decision
 *  block is about the document it sits in. An anchored question, and a question in no document,
 *  are the card the Inbox has always drawn. */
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
  /** The reader's own answer landed; the list selects the next row. */
  onAnswered: (askId: string) => void;
  /** The reader's own Assign to me from the head started, or has stopped being in flight or
   *  refused (`ReadingPaneHead`). */
  onAssignWrite: (askId: string, live: boolean) => void;
  /** The head's Snooze write is in flight or refused, or has stopped being either: the Inbox
   *  keeps a live row listed, which is what keeps this column on it long enough for a refusal
   *  to be read. */
  onSnoozeLive: (askId: string, live: boolean) => void;
  /** The selected row: an open ask, or a thread of the reader's own. */
  row: InboxListRow;
  viewer: string | undefined;
}

/** What every flow's head is given; each adds the controls that are its own. */
interface PaneFlowProps {
  ask: InboxRow;
  onAnswered: (askId: string) => void;
  onAssignWrite: (askId: string, live: boolean) => void;
  onSnoozeLive: (askId: string, live: boolean) => void;
  viewer: string | undefined;
}

/** The question's own card, which the column draws for a question in no document and for one
 *  whose document it could not open. One card per question: the card holds the answer the
 *  reader gave in it, so the next question selected is a card of its own rather than this one
 *  showing that answer. */
function QuestionCard({
  ask,
  head,
  onAnswered,
}: Pick<PaneFlowProps, "ask" | "onAnswered"> & { head?: AskCardHead }): ReactNode {
  return (
    <AskCard
      ask={ask}
      fullWidth
      head={head ?? { issueLine: true }}
      initialThread={{ ask, ...ask.thread }}
      key={ask.id}
      onAnswered={onAnswered}
      variant="full"
    />
  );
}

/** An anchored question, and a question in no document: the card, whose frame's head carries
 *  the issue and the Inbox's controls (dispatch://INFRA-6758), so the column draws no head line
 *  of its own above it. In a phone's reading view the strip carries the kind, the urgency and
 *  the title, the card its own actions under its question, and the view's More panel Open page
 *  and the copy handles alone (`ReadingPaneHead`'s `actionsInCard`). */
function CardBody({
  ask,
  onAnswered,
  onAssignWrite,
  onSnoozeLive,
  viewer,
}: PaneFlowProps): ReactNode {
  const phone = useContext(ReadingViewSlotsContext) !== null;
  return (
    <PaneFrame
      head={
        phone ? (
          <ReadingPaneHead
            actionsInCard
            artifact={undefined}
            ask={ask}
            key={ask.id}
            onAnswered={onAnswered}
            onAssignWrite={onAssignWrite}
            onNextChange={undefined}
            onSkipToAnswer={undefined}
            onSnoozeLive={onSnoozeLive}
            sectionBlockId={undefined}
            viewer={viewer}
          />
        ) : null
      }
    >
      <QuestionCard
        ask={ask}
        head={{
          issueLine: true,
          onAssignWrite,
          onSnoozeLive,
          openPage: openPagePath(ask, undefined),
          viewer,
        }}
        onAnswered={onAnswered}
      />
    </PaneFrame>
  );
}

/** Who asked for the approval and when, on one line above the request's words, as the card's
 *  source line says it of a question (dispatch://INFRA-6758; the design's Part 2, 9.2 row 4 and
 *  9.6 row 1): the asker as every surface of today's pages names it, then "asked" and its age. */
function ApprovalSource({ ask }: { ask: InboxRow }): ReactNode {
  const agentText = useAgentText();
  return (
    <p
      className={`mb-2 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurface}`}
      data-approval-source=""
    >
      <span className="whitespace-nowrap">{agentText.label(ask.author)}</span>
      <span aria-hidden="true">·</span>
      <span className="whitespace-nowrap">
        asked <Timestamp at={ask.created_at} />
      </span>
    </p>
  );
}

/** The discussion under an approval request in the reading column, after its document and
 *  before the reader acts (dispatch://INFRA-6758 R2; the design's Part 2, 9.6 row 4: "the thread
 *  should maybe come before the ability to answer"): the replies in the reader's thread order,
 *  with the order control on the thread's head and the fold over the earlier replies, as every
 *  ask card's thread draws them (`AskThread`). It reads the thread under the same key the card
 *  reads it by, seeded from the Inbox row. */
function ApprovalThread({ ask }: { ask: InboxRow }): ReactNode {
  const [order, setOrder] = useThreadOrder();
  const thread = useQuery<AskRead, Error>({
    initialData: { ask, ...ask.thread },
    queryFn: () => getAskThread(ask.id),
    queryKey: ["ask-thread", ask.id],
    staleTime: Number.POSITIVE_INFINITY,
  });
  return <AskThread ask={ask} onOrderChange={setOrder} order={order} thread={thread} />;
}

/** How many blocks of the version drawn in `content` are marked as changed. The marks are drawn
 *  into the editor after the headless engine warms, and `changeMarksAgainst` marks nothing for
 *  an engine that never warmed or refused the baseline, so "Next change" is offered, and the
 *  marking line counts, what is drawn rather than a baseline that merely loaded. The column keeps
 *  one watch on the frame it draws into: another question replaces the blocks under it, which is
 *  a change like any other and is read the same way. */
function useMarkedBlocks(content: RefObject<HTMLDivElement | null>): number {
  const [marked, setMarked] = useState(0);
  useEffect(() => {
    const drawn = content.current;
    if (drawn === null) {
      return;
    }
    const read = () => setMarked(drawn.querySelectorAll(`.${CHANGED_BLOCK_CLASS}`).length);
    read();
    // A decoration lands either as a class on a block already drawn or with the blocks the
    // editor draws when it mounts, so both are watched.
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

/** The approval a shown document is marked against: its version, and who approved it where the
 *  request names them. */
type MarkedAgainst = { by?: NonNullable<AskApproval["approved"]>["by"]; version: number };

/** The line over an approval's document that says what is marked in it (dispatch://INFRA-6758;
 *  the design's Part 2, 9.6 row 3): how many blocks changed since the version a person last
 *  approved, and who approved it where the request names them, or that nothing is marked
 *  because no earlier version was approved. */
function MarkingLine({
  approved,
  marked,
  name,
}: {
  approved: MarkedAgainst | undefined;
  marked: number;
  name: string;
}): ReactNode {
  const agentText = useAgentText();
  const changes = `${marked} ${marked === 1 ? "change" : "changes"} since v${approved?.version}`;
  return (
    <p className={`mb-2 text-xs ${textMutedOnSurface}`} data-approval-marking="">
      {approved === undefined
        ? `No change is marked: no earlier version of ${name} was approved`
        : approved.by === undefined
          ? changes
          : `${changes}, which ${agentText.label(approved.by)} approved`}
    </p>
  );
}

/** One tab for each document and version an approval request covers ("spec.md v53",
 *  "verification.md v17"), which picks the document the column draws (dispatch://INFRA-6758;
 *  the design's Part 2, 9.6 row 3). Nothing for a request on one document. */
function DocumentTabs({
  documents,
  onPick,
  shown,
}: {
  documents: readonly AskApprovalDocument[];
  onPick: (artifactId: string) => void;
  shown: string;
}): ReactNode {
  if (documents.length < 2) return null;
  return (
    <div aria-label="Documents of the request" className="mb-2 flex flex-wrap gap-2" role="tablist">
      {documents.map((document) => {
        const selected = document.artifact_id === shown;
        return (
          <button
            aria-selected={selected}
            className={`ds-control inline-flex h-7 items-center rounded-md border-b-2 px-2 text-sm max-md:h-9 ${
              selected
                ? `font-semibold ${activeTabIndicatorBorder} ${activeTabIndicatorText}`
                : `border-transparent ${textMutedOnSurface}`
            }`}
            data-approval-document-tab={document.artifact_id}
            key={document.artifact_id}
            onClick={() => onPick(document.artifact_id)}
            role="tab"
            type="button"
          >
            {`${document.name} v${document.version}`}
          </button>
        );
      })}
    </div>
  );
}

/** An approval request: the document's latest version - the version Approve approves - with
 *  every word changed since the last approval marked, and "Next change" stepping the marks. */
function ApprovalBody({
  approval,
  artifactId: firstArtifactId,
  ask,
  onAnswered,
  onAssignWrite,
  onSnoozeLive,
  viewer,
}: PaneFlowProps & { approval: AskApproval; artifactId: string }): ReactNode {
  // The document the column draws: the request's first, or the one the reader picked from its
  // tabs for this request.
  const [picked, setPicked] = useState<{ artifactId: string; askId: string } | undefined>();
  const artifactId =
    picked !== undefined && picked.askId === ask.id ? picked.artifactId : firstArtifactId;
  const documents = approval.documents ?? [];
  const shownDocument = documents.find((document) => document.artifact_id === artifactId);
  const scroller = useRef<HTMLElement>(null);
  const content = useRef<HTMLDivElement>(null);
  /** Where "Next change" stands in the marked blocks, and the question it stands in: another
   *  question is read from its first marked block, not from where the last one was left. */
  const nextChangeAt = useRef({ askId: ask.id, at: 0 });
  /** This column's hold while the request opens, and the one thing that decides its write. The
   *  write is a placement for an opened item, so it is the reader's to end like every other:
   *  the request's own question is drawn from the first frame, and the column stands there
   *  while the document settles and its artifact and version are read, which is long enough
   *  for a reader to scroll in. No `drawing()` is ever called on it, so neither of its clocks
   *  starts: it holds until the reader presses, scrolls, touches or types in the column, or
   *  until the write below lets it go. */
  const hold = useRef<SectionHold | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);

  const user = useQuery(whoAmIQuery()).data;
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  // The version the shown document is marked against: for the request's first document, the
  // approval the request follows; for another, the document's own approval where a person
  // approved it.
  const shownApproval = artifactQuery.data?.approval;
  const approvedMark: MarkedAgainst | undefined =
    artifactId === firstArtifactId
      ? approval.approved
      : shownApproval?.state === "approved" && typeof shownApproval.version === "number"
        ? { version: shownApproval.version }
        : undefined;
  const approvedVersion = approvedMark?.version;
  // The version the request is marked against: the document's last approval by any person, read
  // under the document page's own version key, as today's card reads it (`EarlierApproval`).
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
  // The baseline the version is marked against, as the answer carried it: Go's reading where it
  // sent one, and the stored text itself where it did not - a pod of the build before this one,
  // or a version whose text is empty, for which the server builds no tree. The marks are drawn
  // from whichever of the two arrived (`changeMarksAgainst`), so a rolling deploy leaves the
  // approver reading an unmarked document for no longer than it takes to answer.
  const baselineText = isText(baselineQuery.data) ? baselineQuery.data : undefined;
  const changeBaseline =
    baselineText === undefined
      ? undefined
      : { markdown: baselineText.markdown, tree: baselineText.markdown_tree };
  const latestVersion =
    artifact === undefined ? undefined : versionsNewestFirst(artifact.versions)[0]?.number;
  // A document the column cannot read, and a request on a document that holds no version to
  // show, both fall back to the card.
  const failed = artifactQuery.isError || (artifact !== undefined && latestVersion === undefined);
  // The version the column draws, read under the key `VersionView` reads it by: both readers
  // share the one cache entry, so naming it here costs the page no second request, and the
  // answer tells the column when the text it shows has landed.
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
  /** The request the column has read a version for, which is what the start of the column is
   *  written for: the one scroller outlives the row, so a second request on a document opens
   *  where the first one was left unless the column is sent back. The write waits for the
   *  version's text, so a request whose version has not been read yet writes nothing at all;
   *  where the body under the question is still a skeleton because another of its reads - the
   *  signed-in person, or the approval's own baseline - has not landed, the write lands under
   *  the question all the same. A version the column could not read, and a document it could
   *  not read, each hold no text and write nothing, which leaves the reader where they were. */
  const opened = isText(versionQuery.data) ? ask.id : undefined;
  // One hold for each request, which is what `[ask.id]` is here for: the reader who moved this
  // column has moved it for the request they moved it in, and the next request is placed.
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
    // Keyed on the request and not on the version number: a later version of the same request
    // is a redraw of what the column already holds, drawn from its own start, so it is left
    // alone and a reader reading one is not pulled back up.
    //
    // The start is written straight rather than through `scrollElementToTop`: that one measures
    // the move against the drawn rects, and where nothing is laid out every rect is zero and
    // the move computes to nothing.
    column.scrollTop = 0;
    // Once for each request, and the hold is what says so: let go here, it answers no to every
    // later pass of this request - a new version of the document, or a read that failed and
    // recovered - and the next request the reader opens arms a hold of its own.
    held.release();
  }, [opened]);

  const marked = useMarkedBlocks(content);

  const askId = ask.id;
  /** The next block the version marks as changed, wrapping at the end of the document. */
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
    // The card the column falls back to draws the whole question itself, and the question
    // belongs on screen once: a block above that card would say it twice.
    if (failed) {
      return <QuestionCard ask={ask} onAnswered={onAnswered} />;
    }
    /** The question the request itself asks, which is the requester's own words about the
     *  document below it, under who asked it and when, and over the approval the request
     *  follows with its Show diff (dispatch://INFRA-6758; the design's Part 2, 9.6 rows 1 and
     *  2). `AskCard`'s renderer draws the words, so a message with a list or a link reads as it
     *  was written, and a rule tells it from the document's first paragraph. */
    const question = (
      <div className={`mb-3 border-b pb-3 ${borderDefault}`} data-testid="pane-approval-question">
        <ApprovalSource ask={ask} />
        <MarkdownBody
          markdown={ask.question}
          source={textSourceOf("ask", ask.id, ask.issue_key)}
          surface="approval-ask-question"
          tree={ask.question_tree}
        />
        <EarlierApproval approval={approval} />
      </div>
    );
    /** Whether the document below the question is still opening: every read `VersionView` needs
     *  has to have landed before the column can draw it. */
    const opening =
      !settled ||
      artifact === undefined ||
      user === undefined ||
      latestVersion === undefined ||
      (approvedVersion !== undefined && baselineQuery.isPending);
    // The question stands while the skeleton does: it is the pane's alone to draw, and waits
    // on none of the document's reads.
    return (
      <>
        {question}
        <DocumentTabs
          documents={documents}
          onPick={(picking) => setPicked({ artifactId: picking, askId: ask.id })}
          shown={artifactId}
        />
        {opening ? null : (
          <MarkingLine
            approved={approvedMark}
            marked={marked}
            name={shownDocument?.name ?? approval.name}
          />
        )}
        {opening ? (
          <LoadingSkeleton label={`Opening ${shownDocument?.name ?? approval.name}`} />
        ) : (
          <VersionView
            artifactId={artifact.id}
            // The pane draws no ask row over a stored version: the blocks of the version carry
            // what was decided in them, and a column the reader flips through with `j` reads no
            // list of the document's asks to name their askers.
            asks={[]}
            changeBaseline={changeBaseline}
            createdAt={
              (artifact.versions ?? []).find((version) => version.number === latestVersion)
                ?.created_at
            }
            highlight={undefined}
            issueKey={artifact.issue_key}
            owner={
              artifact.issue_key === null
                ? { project: artifact.project, slug: artifact.slug }
                : undefined
            }
            version={latestVersion}
          />
        )}
        <ApprovalThread ask={ask} />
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
          onAssignWrite={onAssignWrite}
          onNextChange={marked > 0 ? nextChange : undefined}
          onSkipToAnswer={undefined}
          onSnoozeLive={onSnoozeLive}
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

/** A question written as a decision block: the live document, drawn by the document page's own
 *  component in its pane surface, scrolled so that the heading of the question's section sits
 *  at the top of the column, with a bar marking the section down to the block. */
function DecisionBody({
  artifactId,
  ask,
  blockId,
  onAnswered,
  onAssignWrite,
  onSnoozeLive,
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
          onAssignWrite={onAssignWrite}
          onNextChange={undefined}
          onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}
          onSnoozeLive={onSnoozeLive}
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

/**
 * The Inbox's reading column: what the selected row is, where it is answered.
 *
 * A question is one of three flows, each with only its own reads and its own effects under the
 * one head: a question written as a decision block (`DecisionBody`), an approval request
 * (`ApprovalBody`), and a question in no document (`CardBody`), which is what a question whose
 * document could not be opened falls back to as well — the column never shows the document
 * page's rebuild or repair prompts. A Reply or an Agent row is one of four thread bodies
 * (`ThreadPane.tsx`), which fall back the same way.
 *
 * Each flow keys its head by the ask: the head's controls hold the writes they made -
 * `Snoozing…`, a refusal and its Retry - so the next question selected is drawn under a head of
 * its own, never under this one still showing the last question's.
 */
export function ReadingPane({
  onAnswered,
  onAssignWrite,
  onSnoozeLive,
  row,
  viewer,
}: ReadingPaneProps): ReactNode {
  if (row.kind === "thread") {
    return <ThreadPane thread={row.thread} />;
  }
  const ask = row.ask;
  const subject = subjectOf(ask);
  const flow = { ask, onAnswered, onAssignWrite, onSnoozeLive, viewer };
  if (subject.kind === "approval") {
    return <ApprovalBody {...flow} approval={subject.approval} artifactId={subject.artifactId} />;
  }
  if (subject.kind === "decision") {
    return <DecisionBody {...flow} artifactId={subject.artifactId} blockId={subject.blockId} />;
  }
  return <CardBody {...flow} />;
}
