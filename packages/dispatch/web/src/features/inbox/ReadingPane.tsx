import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { isText } from "../../api/artifact-version";
import { api } from "../../api/client";
import { artifactQueryOptions, whoAmIQuery } from "../../api/queries";
import type {
  Artifact,
  AskApproval,
  AskApprovalDocument,
  InboxRow,
  Version,
} from "../../api/types";
import { dsGhostControl } from "../../components/design-controls";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { activeTabIndicatorBorder, activeTabIndicatorText } from "../../theme/classes";
import { borderDefault, borderTransparent, textMutedOnSurface } from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import type { AskAnswered } from "../ask-body/ask-writes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { CHANGED_BLOCK_CLASS } from "../doc/change-marks";
import { documentPlace } from "../doc/document-define";
import { liveTextQueryOptions, ownerAsksQueryOptions } from "../doc/ProofDocument";
import { putTheBoxAt } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { type ServedAsk, servedAskOfBlock } from "../doc/typed-block-drawing";
import { VersionView } from "../doc/VersionView";
import { useAgentText } from "../refs/AgentName";
import {
  APPROVAL_REQUEST_WORDS,
  ApprovalState,
  awaitsReview,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { AskCard, type AskCardHead } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { COLUMN_LIMIT_MS, COLUMN_QUIET_MS } from "./column-limit";
import { DoneAskPane, DoneContext } from "./DonePane";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { type InboxListRow, rowApprovalGate, rowId } from "./list-row";
import { DocumentPane, PaneFrame, useSettledOnDocument } from "./PaneDocument";
import { holdSection, type SectionHold } from "./pane-placement";
import { ApprovalLines, HeadReviewsContext, openPagePath } from "./ReadingPaneHead";
import { isUnassigned } from "./sections";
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
  onAnswered: AskAnswered;
  openTiming?: InboxOpenTiming | undefined;
  /** The selected row: an open ask, or a thread of the reader's own. */
  row: InboxListRow;
  viewer: string | undefined;
}

/** What every flow's head is given; each adds the controls that are its own. */
interface PaneFlowProps {
  ask: InboxRow;
  onAnswered: AskAnswered;
  viewer: string | undefined;
}

/** The head a question's card carries in this column: the issue's line, the Inbox's own
 *  controls, and Open page in the "⋯" (the design's Part 2, 9.2 and 9.4). `sectionBlockId`
 *  opens the page at the section the column is scrolled to, where the column shows a document.
 *
 *  The card drawn in a document's place carries the same head: a question whose document could
 *  not be opened falls back to its own card, and the reader loses no control by it (step 9's
 *  review, fix 5). */
function columnHead({ ask, viewer }: PaneFlowProps, sectionBlockId?: string): AskCardHead {
  return {
    assigns: true,
    elementTiming: "inbox-content",
    issueLine: true,
    openPage: openPagePath(ask, sectionBlockId),
    snoozes: true,
    // Assign to me is offered on an issue nobody holds (the design's Part 2, 9.2 row 1). The
    // card the column draws reads its question from the ask's own read, which carries no
    // assignee, so the row the list holds says whether anybody holds the issue.
    unassigned: isUnassigned({ ask, kind: "ask" }),
    viewer,
  };
}

/** The question's own card, which the column draws for a question in no document and for one
 *  whose document it could not open. One card per question: the card holds the answer the
 *  reader gave in it, so the next question selected is a card of its own rather than this one
 *  showing that answer. Its hand-on, and the answer or decline it sent, are the Inbox's writes,
 *  by ask, so the card drawn for the question again shows any of them still out or refused. */
function QuestionCard({
  ask,
  head,
  onAnswered,
}: Pick<PaneFlowProps, "ask" | "onAnswered"> & { head?: AskCardHead }): ReactNode {
  return (
    <AskCard
      ask={ask}
      approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
      head={head ?? { elementTiming: "inbox-content", issueLine: true }}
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
 *  the title, and the card its own actions under its question; the view draws no More, since
 *  the head's panel holds nothing (step 9's review, fix 5). */
function CardBody(flow: PaneFlowProps): ReactNode {
  return (
    <PaneFrame head={null}>
      <QuestionCard ask={flow.ask} head={columnHead(flow)} onAnswered={flow.onAnswered} />
    </PaneFrame>
  );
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

/**
 * The box under an approval's question, held to the tallest it has drawn, so nothing above a
 * reader's place in the column moves while a read of what it draws is out (point 6 of "Layout",
 * `web/src/AGENTS.md`). The box draws its loading skeleton, then the document's own loading line,
 * then the document, and each is shorter than another on some document: a reader at the foot of
 * a long question was pulled up at every step. The card holds the box between the question and
 * the thread (`AskCard`'s `documentPanel`), which is where this part's design draws the request's
 * document (the design's Part 2, 9.6 row 3). Its `data-approval-held` attribute names it: the
 * unit and browser rows find it by that.
 *
 * The box holds one block, what it draws. The observer watches that block, whose height is what
 * the box draws without its floor, so no floor is cleared to be measured. A floor raised to what
 * the block draws changes no size, since the box already stands that tall, so it is written at
 * once, inside the notification: nothing can lay out a shorter box, nor clamp the column's scroll
 * to one, before it lands. A floor lowered - only after a width the reader set - shrinks the box,
 * which can take the column's scrollbar away and widen the watched block; written inside the
 * notification, that change can end the browser's observer loop with an error on the window, so
 * it is written on the next frame, and a newer reading of the block replaces it. The floor is
 * measured rather than named, so no height is written down twice. It holds at one width: a width
 * the reader sets reflows the block freely, and the floor starts again from what the block draws
 * there. It holds for one request (`per`), and the next request starts afresh: a later version of
 * the same document that draws shorter than the one before it leaves blank space under it until
 * the reader opens another request, which is the cost of never pulling a reader up while a read
 * they cannot see is out.
 *
 * The observer starts when the box mounts and stops when it unmounts or `per` changes, through
 * the box's own ref, so a box that mounts late - after a document read that failed is read again
 * - is held as one that mounted first is.
 */
function FloorHeld({ children, per }: { children: ReactNode; per: string }): ReactNode {
  // biome-ignore lint/correctness/useExhaustiveDependencies: `per` is what starts the floor afresh, and the ref reads nothing of it.
  const hold = useCallback(
    (box: HTMLDivElement | null) => {
      const drawn = box?.firstElementChild;
      if (box === null || drawn === null || drawn === undefined) {
        return;
      }
      /** The tallest the block has drawn at its present width. */
      let held = 0;
      /** The floor written on the box. */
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
    // The box carries its own name: this part's card draws it inside the frame, under the
    // question, the request's state and its replies, so the rows that hold its floor find it by
    // this mark rather than as the question's next element (INFRA-5200's own rows).
    <div className="min-w-0" data-approval-held="" ref={hold}>
      <div>{children}</div>
    </div>
  );
}

/** The approval a shown document is marked against: its version, and who approved it where the
 *  request names them. */
type MarkedAgainst = { by?: NonNullable<AskApproval["approved"]>["by"]; version: number };

/** The line over an approval's document that says what is marked in it (dispatch://INFRA-6758;
 *  the design's Part 2, 9.6 row 3): the document and the version the panel draws, how many
 *  blocks changed since the version a person last approved, and who approved it where the
 *  request names them, or that nothing is marked because no earlier version was approved.
 *
 *  "Next change", which steps those marked blocks, stands here, in the document's own head,
 *  beside the count it steps - not on a loose line over the card, where it drew a second head
 *  above the frame's own (the design's Part 2, 9.6 row 3 and 9.4; step 9's review, fix 5).
 *  None where the version marks nothing: there is no change to step to. */
function MarkingLine({
  approved,
  marked,
  name,
  onNextChange,
  version,
}: {
  approved: MarkedAgainst | undefined;
  marked: number;
  name: string;
  /** Moves the column to the next block marked as changed; undefined when nothing is marked. */
  onNextChange: (() => void) | undefined;
  version: number;
}): ReactNode {
  const agentText = useAgentText();
  const changes = `${marked} ${marked === 1 ? "change" : "changes"} since v${approved?.version}`;
  return (
    <p
      className={`mb-2 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurface}`}
      data-approval-marking=""
    >
      {approved === undefined
        ? `No change is marked: no earlier version of ${name} was approved`
        : `${name} v${version}: ${
            approved.by === undefined
              ? changes
              : `${changes}, which ${agentText.label(approved.by)} approved`
          }`}
      {onNextChange === undefined ? null : (
        <button className={dsGhostControl} onClick={onNextChange} type="button">
          Next change
        </button>
      )}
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
                : `${borderTransparent} ${textMutedOnSurface}`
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

/** The version of the shown document the panel draws, which reaches every version the document
 *  has (dispatch://INFRA-6758; the design's Part 2, 9.6 row 3): picking one marks it against the
 *  earlier approval, and the marking line names it. The control names itself, as the document
 *  page's own picker does (`issue/SpecToolbar.tsx`), so the panel takes no label row above it. */
function VersionControl({
  onPick,
  shown,
  versions,
}: {
  onPick: (version: number) => void;
  shown: number;
  versions: readonly Version[];
}): ReactNode {
  if (versions.length === 0) return null;
  return (
    // The select is a replaced element and draws no `::after`, so the press square a finger is
    // owed stands on the box around it (`ds-press`, `styles.css`; the design's Part 5, 22.3,
    // read by the hit-target audit of `e2e/header-ask-card.e2e.ts`).
    <span className="ds-press mb-2 inline-flex max-w-56 min-w-0">
      <select
        aria-label={`Version ${shown}`}
        className={`ds-control h-7 w-full min-w-0 truncate rounded-md border px-2 text-sm max-md:h-9 ${borderDefault}`}
        data-approval-version=""
        onChange={(event) => onPick(Number(event.target.value))}
        value={shown}
      >
        {versions.map((version) => (
          <option key={version.number} value={version.number}>
            {`Version ${version.number}`}
          </option>
        ))}
      </select>
    </span>
  );
}

/** The document and version an approval's panel draws: the artifact as it was read, so a pick
 *  whose read fails leaves what the reader was reading on the screen. */
interface DrawnVersion {
  readonly artifact: Artifact;
  readonly version: number;
}

/** An approval request's document, inside the card and after the question (the design's Part 2,
 *  9.6 row 3): one tab for each document and version the request covers, the version control,
 *  the line that says what is marked, and the version itself with every change since the last
 *  approval marked. A read that fails keeps what the panel showed and says so, with Retry. */
function ApprovalDocument({
  approval,
  ask,
  firstArtifactId,
  marked,
  onDrawn,
  onNextChange,
  onOpened,
}: {
  approval: AskApproval;
  ask: InboxRow;
  firstArtifactId: string;
  marked: number;
  /** Moves the column to the next block marked as changed, which the marking line offers
   *  (`MarkingLine`). */
  onNextChange: () => void;
  /** The request whose document the panel has read whole or failed to read, which is when the
   *  card draws what answers it (`ApprovalBody`). */
  onDrawn: (askId: string) => void;
  /** The request whose version the panel has drawn, which the column's own start is written
   *  for (`ApprovalBody`). */
  onOpened: (askId: string) => void;
}): ReactNode {
  // The document and version the reader asked for, for this request alone: another request
  // opens at its own first document and latest version.
  const [asked, setAsked] = useState<
    { artifactId: string; askId: string; version?: number } | undefined
  >(undefined);
  const askedHere = asked?.askId === ask.id ? asked : undefined;
  const documents = approval.documents ?? [];
  const artifactId = askedHere?.artifactId ?? firstArtifactId;
  const settled = useSettledOnDocument(artifactId);
  const user = useQuery(whoAmIQuery()).data;
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  const artifact = artifactQuery.data;
  const versions = artifact === undefined ? [] : versionsNewestFirst(artifact.versions);
  const latestVersion = versions[0]?.number;
  const version = askedHere?.version ?? latestVersion;
  // The version the column draws, read under the key `VersionView` reads it by: both readers
  // share the one cache entry, so naming it here costs the page no second request, and the
  // answer tells the column when the text it shows has landed.
  const versionQuery = useQuery({
    enabled: settled && version !== undefined,
    queryFn: () => {
      if (version === undefined) {
        throw new Error("A version read needs the version to read.");
      }
      return api.getArtifactVersion(artifactId, version);
    },
    queryKey: ["artifact", artifactId, "version", version],
  });
  // What the panel draws: the last document and version it read whole. A pick whose read fails
  // leaves this one on the screen, under the failure and its Retry (the plan's states with
  // timing: the panel keeps what it showed). A version is drawn once the baseline it is marked
  // against has landed with it: the view takes the baseline as it mounts, so a version drawn
  // before it stands unmarked under a marking line that counts nothing.
  const [drawn, setDrawn] = useState<DrawnVersion | undefined>(undefined);
  const [readyVersion, setReadyVersion] = useState<DrawnVersion>();
  const onVersionReady = useCallback(() => {
    setReadyVersion(drawn);
  }, [drawn]);
  const read = isText(versionQuery.data) ? versionQuery.data : undefined;
  const drawnId = drawn?.artifact.id;
  const drawnVersion = drawn?.version;
  // Told in the layout pass that draws the version, not after it: the column's own start is
  // written for the request this report opens (`ApprovalBody`), and a report that waits for
  // the pass after the drawing lets a reader move the drawn document first and be pulled back
  // up by the write that follows them.
  useLayoutEffect(() => {
    if (drawnId !== undefined && drawnVersion !== undefined) onOpened(ask.id);
  }, [ask.id, drawnId, drawnVersion, onOpened]);
  // The approval the version is marked against: for the request's first document, the approval
  // the request follows; for another, that document's own approval where a person approved it.
  // It is read of the document the reader asked for, beside its version and not after it: the
  // marks are drawn from the baseline the version view holds as it mounts, so a baseline read
  // that starts only once the version is drawn leaves the document unmarked.
  const shownApproval = artifact?.approval;
  const approvedMark: MarkedAgainst | undefined =
    artifactId === firstArtifactId
      ? approval.approved
      : shownApproval?.state === "approved" && typeof shownApproval.version === "number"
        ? { version: shownApproval.version }
        : undefined;
  const approvedVersion = approvedMark?.version;
  // The version the marks are read against: the document's last approval by any person, read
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
  // The baseline the version is marked against, as the answer carried it: Go's reading where it
  // sent one, and the stored text itself where it did not - a pod of the build before this one,
  // or a version whose text is empty, for which the server builds no tree. The marks are drawn
  // from whichever of the two arrived (`changeMarksAgainst`), so a rolling deploy leaves the
  // approver reading an unmarked document for no longer than it takes to answer. A baseline of
  // another document than the drawn one marks nothing: the panel keeps the last document it
  // read whole while a pick of another is still being read.
  const baselineText =
    drawn !== undefined && drawn.artifact.id === artifactId && isText(baselineQuery.data)
      ? baselineQuery.data
      : undefined;
  const changeBaseline =
    baselineText === undefined
      ? undefined
      : { markdown: baselineText.markdown, tree: baselineText.markdown_tree };
  // The server's read of the ask each block of the version shows, read as the document page reads
  // it (`ProofDocument`'s `servedAsk`), under its keys: the asks of the document's owner, and then
  // what the live text answers for the block in its asks. A version this build writes keeps an
  // answered block's state, and who answered it and when, but not the words or the options
  // chosen: the server holds those on the ask alone, so the block's card reads them from here.
  // Both reads wait for the version and start only where it holds an ask block, by the test the
  // server makes of a text before it reads its asks (docs.holdsAskOpener): whether it holds
  // `:ask{`, which every ask block's opener holds from its fence's last colon on and the opener
  // of a plan task, `:::plan_task{`, does not. `VersionView` reads the server's read only for an
  // ask block of that version.
  const issueKey = artifact?.issue_key ?? null;
  const readsAsks = settled && artifact !== undefined && read?.markdown.includes(":ask{") === true;
  const asksQuery = useQuery({
    ...ownerAsksQueryOptions(artifactId, issueKey),
    enabled: readsAsks,
  });
  const liveTextQuery = useQuery({ ...liveTextQueryOptions(artifactId), enabled: readsAsks });
  const servedAsk = (blockId: string): ServedAsk | undefined =>
    servedAskOfBlock(asksQuery.data ?? [], liveTextQuery.data, artifactId, blockId);
  /** Whether what the marks are read against has landed: the baseline, where the request names
   *  an approval to mark against, and nothing to wait for where it names none. */
  const baselineSettled = approvedVersion === undefined || !baselineQuery.isPending;
  // The version the panel draws next, which it takes once its text and that baseline are both
  // in: `VersionView` reads the baseline as it mounts (c-fixes: the marking line counted 0 and
  // no block was marked, because the version was drawn before the baseline landed).
  useEffect(() => {
    if (artifact === undefined || version === undefined || read === undefined || !baselineSettled) {
      return;
    }
    setDrawn((was) =>
      was?.artifact.id === artifact.id && was.version === version ? was : { artifact, version }
    );
  }, [artifact, baselineSettled, read, version]);
  const shownDocument = documents.find(
    (document) => document.artifact_id === (drawnId ?? artifactId)
  );
  const name = shownDocument?.name ?? approval.name;
  /** The document the reader asked for, which names what the panel says it is opening while its
   *  read is out: a pick of another tab keeps the document on the screen until its own lands. */
  const askedName =
    documents.find((document) => document.artifact_id === artifactId)?.name ?? approval.name;
  // A read the panel could not make: the document, or the version asked for. The panel keeps
  // what it drew and says so, with Retry; with nothing drawn yet, the failure stands alone.
  const failed =
    artifactQuery.isError ||
    versionQuery.isError ||
    (artifact !== undefined && latestVersion === undefined);
  /** Whether the panel is still reading what it was asked for: with nothing drawn yet, and with
   *  a pick of another document or version whose read is still out, which it says while the
   *  document it drew stands (the plan's states with timing). */
  const opening =
    !failed &&
    (drawn === undefined
      ? !settled ||
        user === undefined ||
        version === undefined ||
        !baselineSettled ||
        versionQuery.isPending ||
        read !== undefined
      : drawn.artifact.id !== artifactId || drawn.version !== version || readyVersion !== drawn);
  // Told once the panel holds what it was asked for - or has failed to read it - and the box
  // it draws has held its height for `COLUMN_QUIET_MS`: what answers the request is drawn only
  // then, so Approve and Request changes take the place they will keep at the first frame that
  // draws them, rather than standing in a column the document has yet to fill and flowing down
  // it as it does (row 26; the owner, 2026-12-02 04:44Z). The version's text landing is not
  // enough: the editor paints the version's blocks over the passes after it, and each one that
  // lands moves everything under the document. The clocks are the column's own
  // (`inbox/column-limit.ts`), the ones its placement keeps, so no drawing that never settles
  // holds the answer back past `COLUMN_LIMIT_MS`, and a read that failed draws it at once: the
  // request is answerable with the document unread.
  const panel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = panel.current;
    if (box === null || opening) return;
    let quiet: number | undefined;
    // The observer reports the box as it starts watching, so a panel that is already still
    // starts the quiet clock at once.
    const watching = new ResizeObserver(() => {
      window.clearTimeout(quiet);
      quiet = window.setTimeout(() => onDrawn(ask.id), COLUMN_QUIET_MS);
    });
    watching.observe(box);
    const limit = window.setTimeout(() => onDrawn(ask.id), COLUMN_LIMIT_MS);
    return () => {
      window.clearTimeout(quiet);
      window.clearTimeout(limit);
      watching.disconnect();
    };
  }, [ask.id, onDrawn, opening]);
  return (
    <div data-approval-panel="" ref={panel}>
      <DocumentTabs
        documents={documents}
        onPick={(picking) => setAsked({ artifactId: picking, askId: ask.id })}
        shown={drawnId ?? artifactId}
      />
      {drawn === undefined ? null : (
        <VersionControl
          onPick={(picked) =>
            setAsked({ artifactId: drawn.artifact.id, askId: ask.id, version: picked })
          }
          shown={drawn.version}
          versions={
            drawn.artifact === artifact ? versions : versionsNewestFirst(drawn.artifact.versions)
          }
        />
      )}
      {drawn === undefined ? null : (
        <MarkingLine
          approved={approvedMark}
          marked={marked}
          name={name}
          onNextChange={marked > 0 ? onNextChange : undefined}
          version={drawn.version}
        />
      )}
      {failed ? (
        <QueryError
          message={APPROVAL_REQUEST_WORDS.read_failed}
          onRetry={() => {
            void artifactQuery.refetch();
            void versionQuery.refetch();
          }}
          retrying={artifactQuery.isFetching || versionQuery.isFetching}
        />
      ) : null}
      {opening ? <LoadingSkeleton label={`Opening ${askedName}`} /> : null}
      {drawn === undefined || user === undefined ? null : (
        <VersionView
          artifactId={drawn.artifact.id}
          // The pane names no asker over a stored version, so it passes no ask rows. Each
          // block's answer is the server's read of its ask (`servedAsk`).
          asks={[]}
          changeBaseline={changeBaseline}
          createdAt={
            (drawn.artifact.versions ?? []).find((each) => each.number === drawn.version)
              ?.created_at
          }
          highlight={undefined}
          definePlace={documentPlace(drawn.artifact)}
          issueKey={drawn.artifact.issue_key}
          keyScope="inbox"
          key={`${drawn.artifact.id}:${drawn.version}`}
          onReady={onVersionReady}
          owner={
            drawn.artifact.issue_key === null
              ? { project: drawn.artifact.project, slug: drawn.artifact.slug }
              : undefined
          }
          servedAsk={servedAsk}
          version={drawn.version}
        />
      )}
    </div>
  );
}

/**
 * An approval request in the card's frame (dispatch://INFRA-6758; the design's Part 2, 9.6): the
 * card's head, its source line and the request's question, then the approval's state and the
 * approval it follows with Show diff, then the document inside the card - the tabs, the version
 * control, the marking line and the version with every change since the last approval marked -
 * and under it the thread, with Approve, the request for changes and the note box standing next
 * to the newest reply, as every card's answer stands (c-fixes row 12; INFRA-6758's architect,
 * dispatch://INFRA-6758/comment/788d895d-8660-4435-8d28-570471f8f84e). "Next change" stands in
 * the document's own head, beside the marking line that counts what it steps, never on a loose
 * line over the card (the design's Part 2, 9.6 row 3; step 9's review, fix 5).
 */
function ApprovalBody({
  approval,
  artifactId: firstArtifactId,
  ask,
  onAnswered,
  viewer,
}: PaneFlowProps & { approval: AskApproval; artifactId: string }): ReactNode {
  // The Inbox hears the card's chip review from its press, since its row is named leaving from
  // there (`HeadReviewsContext`); outside an Inbox no list hears it.
  const reviews = useContext(HeadReviewsContext);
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
  /** The request whose document the panel has drawn, which is what the start of the column is
   *  written for: the one scroller outlives the row, so a second request on a document opens
   *  where the first one was left unless the column is sent back. */
  const [opened, setOpened] = useState<string | undefined>(undefined);
  const onOpened = useCallback((askId: string) => setOpened(askId), []);
  /** The request whose document the panel has read whole or failed to read: what answers the
   *  request is drawn once it has, so Approve and Request changes stand in the place they will
   *  keep from the first frame that draws them, rather than in a column the document has yet
   *  to fill (row 26). */
  const [drawnFor, setDrawnFor] = useState<string | undefined>(undefined);
  const onDrawn = useCallback((askId: string) => setDrawnFor(askId), []);
  // The request's first document, which the head's strip mark and the approval's state are
  // drawn from (`ApprovalState`, `RequestAwaits`); the panel under the question reads whichever
  // document the reader is on.
  const settled = useSettledOnDocument(approval.artifact_id);
  const artifact = useQuery({
    ...artifactQueryOptions(approval.artifact_id),
    enabled: settled,
  }).data;
  // Whether a document of the request still waits on this reader: while one does the card
  // answers the request under its thread, and once none does the chip beside the question
  // carries Approve and Request changes instead (`ApprovalRequestReview.tsx`), so the two
  // never stand on the one card.
  const requestDocuments = useRequestDocuments(approval, artifact !== undefined);
  // One hold for each request, which is what `[ask.id]` is here for: the reader who moved this
  // column has moved it for the request they moved it in, and the next request is placed. It
  // is armed in the layout pass, before the write below, which reads it in the same pass.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the request is what this effect is of; the hold it arms reads only the scroller's ref.
  useLayoutEffect(() => {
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
  // Written in the layout pass the panel reports its drawing in, so the whole write lands in
  // the one pass: the reader never sees the opened document at the offset the request before
  // it left, and nothing they do to the drawn column afterwards is undone by a later write.
  useLayoutEffect(() => {
    const column = scroller.current;
    const held = hold.current;
    if (opened !== ask.id || column === null || held?.writes() !== true) {
      return;
    }
    // Keyed on the request and not on the version number: a later version of the same request
    // is a redraw of what the column already holds, drawn from its own start, so it is left
    // alone and a reader reading one is not pulled back up.
    //
    // The start is written straight rather than through `scrollElementToTop`: that one measures
    // the move against the drawn rects, and where nothing is laid out every rect is zero and
    // the move computes to nothing. It goes through `putTheBoxAt` all the same, so the write is
    // recorded as the page's own place-keeping and no landing correction watching this column
    // reads it as the reader (`readers-place.ts`).
    putTheBoxAt(column, 0);
    // Once for each request, and the hold is what says so: let go here, it answers no to every
    // later pass of this request - a new version of the document, or a read that failed and
    // recovered - and the next request the reader opens arms a hold of its own.
    held.release();
  }, [ask.id, opened]);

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

  const gate = rowApprovalGate({ ask, kind: "ask" });
  const reviewDocument =
    artifact?.approval !== undefined &&
    artifact.approval.state !== "draft" &&
    gate?.some((line) => line.artifact_id === artifact.id)
      ? artifact.id
      : undefined;
  const review = (
    <ApprovalState
      artifact={artifact}
      ask={ask}
      onReviewFailed={() => reviews?.failed(ask.id)}
      onReviewed={() => onAnswered(ask.id)}
      onReviewSent={() => reviews?.sent(ask.id)}
    />
  );
  // A gate line is one document's fact, not a multi-document request's overall state.
  // Keep that document's Reviews chip while the single overall state names another document.
  const separateGateReview =
    reviewDocument !== undefined &&
    requestDocuments.length > 1 &&
    requestDocuments.some(({ approved }) => approved !== true);
  const gateReview =
    separateGateReview && artifact !== undefined ? (
      <ApprovalChip artifact={artifact} scope={false} showActions={false} variant="header" />
    ) : (
      review
    );
  return (
    <PaneFrame content={content} head={null} scroller={scroller}>
      <AskCard
        approvalAwaits={
          drawnFor === ask.id &&
          (awaitsReview(requestDocuments) ||
            requestDocuments.some(({ approved, failed }) => approved === undefined && failed))
        }
        approvalState={
          // 8 px between the gate lines and the request's state under them: a gate line's chip
          // is a design control, whose 44 px press square hangs up to 8 px past its box under a
          // finger (`styles.css`), and with no room between the two that square would lie over
          // the state's block and take the presses meant for it (the press-square audit of
          // `e2e/header-ask-card.e2e.ts`, on an approval of two documents).
          <div className="flex flex-col gap-2">
            <ApprovalLines gate={gate} review={gateReview} reviewDocument={reviewDocument} />
            {reviewDocument === undefined || separateGateReview ? review : null}
          </div>
        }
        ask={ask}
        documentPanel={
          // The document's box never grows shorter while its reads land (`FloorHeld`,
          // INFRA-5200): the card holds it under the question, so a reader who has scrolled
          // into the request is not pulled up as the skeleton gives way to the document.
          <FloorHeld per={ask.id}>
            <ApprovalDocument
              approval={approval}
              ask={ask}
              firstArtifactId={firstArtifactId}
              marked={marked}
              onDrawn={onDrawn}
              onNextChange={nextChange}
              onOpened={onOpened}
            />
          </FloorHeld>
        }
        head={columnHead({ ask, onAnswered, viewer })}
        initialThread={{ ask, ...ask.thread }}
        key={ask.id}
        onAnswered={onAnswered}
        questionTestId="pane-approval-question"
        variant="full"
      />
    </PaneFrame>
  );
}

/** A question written as a decision block, in the card's frame (dispatch://INFRA-6758; the
 *  design's Part 2, 9.6 row 3): the card's head, source line, question and options, then the
 *  live document inside the card, drawn by the document page's own component in its pane
 *  surface, scrolled so that the heading of the question's section sits at the top of the
 *  column, with a bar marking the section down to the block and "Open in document" in the body;
 *  then the thread with the box the reader answers in beside its newest reply. The block's own
 *  card is left undrawn in that document (`hostedBlockId`): the card around it draws the
 *  question and answers it, so the block would draw both a second time. */
function DecisionBody(flow: PaneFlowProps & { artifactId: string; blockId: string }): ReactNode {
  const { artifactId, ask, blockId, onAnswered } = flow;
  return (
    <DocumentPane
      anchoredThread={undefined}
      around={(document, at) => (
        <AskCard
          ask={ask}
          approvalState={<ApprovalLines gate={rowApprovalGate({ ask, kind: "ask" })} />}
          documentPanel={
            <>
              {/* The way back to the block the question was written as, in the document's own
                  head inside the card, beside the document it steps - never on a loose line
                  over the card, where it drew a second head above the frame's own (the
                  design's Part 2, 9.4 and 9.6 row 3; step 9's review, fix 5). */}
              {at.showsDocument ? (
                <p className="mb-2">
                  <button className={dsGhostControl} onClick={at.skipToBlock} type="button">
                    Skip to the answer
                  </button>
                </p>
              ) : null}
              {document}
            </>
          }
          head={columnHead(flow, at.sectionBlockId)}
          initialThread={{ ask, ...ask.thread }}
          key={ask.id}
          onAnswered={onAnswered}
          variant="full"
        />
      )}
      artifactId={artifactId}
      blockId={blockId}
      fallback={<QuestionCard ask={ask} head={columnHead(flow)} onAnswered={onAnswered} />}
      hostedBlockId={blockId}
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
 * Each flow keys its head by the ask, so the next question selected is drawn under a head of its
 * own. The head holds no write: the Inbox holds each snooze and each Assign to me, by ask, and
 * the head shows its own ask's (`useAskSnoozeWrites`, `AskAssignWritesProvider`).
 */
export function ReadingPane({ onAnswered, openTiming, row, viewer }: ReadingPaneProps): ReactNode {
  useInboxOpenResult(openTiming, row.kind === "ask" ? row.ask : undefined, rowId(row), "ask");
  // In Done an ask the reader answered or replied to opens as its card with their record of it
  // (the panels design, 6.5): an ask whose thread is not dismissed, and a dismissed ask's thread
  // that carries a record.
  const done = useContext(DoneContext);
  if (row.kind === "answered") {
    const { entries, id, listed } = row.answered;
    return (
      <DoneAskPane askId={id} inInbox={listed !== undefined} record={entries} thread={undefined} />
    );
  }
  if (row.kind === "thread") {
    const record = row.thread.kind === "ask" ? done?.records.get(row.thread.thread_id) : undefined;
    if (record !== undefined) {
      return (
        <DoneAskPane
          askId={row.thread.thread_id}
          inInbox={done?.handled.get(rowId(row))?.inInbox === true}
          record={record}
          thread={row.thread}
        />
      );
    }
    return (
      <InboxOpenContext value={openTiming}>
        <ThreadPane thread={row.thread} />
      </InboxOpenContext>
    );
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
}
