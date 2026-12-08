import { hashKey, type QueryKey, type UseQueryResult, useQuery } from "@tanstack/react-query";
import {
  Fragment,
  type KeyboardEvent,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPath, parsePath, useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
} from "../../../api/queries";
import type {
  Actor,
  DisplayTree,
  IssueCheckResults,
  IssueDecisions,
  IssueDetails,
} from "../../../api/types";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import {
  pageDecisionText,
  pageFocusedRow,
  pageInlineLink,
  pageWordsText,
} from "../../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { useAgentText } from "../../refs/AgentName";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { standsFailed } from "../../refs/reference-target";
import { type PagedReferenceRoute, parseNodeReference } from "../../refs/routes";
import { appKeymap } from "../../shell/keymap";
import { agentRoleWord } from "../agent-role";
import { usePaneStands } from "../contents-frame";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { useDocumentAdmissions } from "../document-admission";
import { useDocumentStage } from "../document-stage";
import { useSetFocusedNode } from "../focused-node";
import { type HeadingGroups, type HeadingWords, useOfferHeadings } from "../heading-groups";
import { IssueLink as Link } from "../IssueLink";
import { type BriefCounts, IssueThreeThings } from "../IssueThreeThings";
import { focusedNodeOf, type OutlineRequest, useReleaseFocus } from "../IssueTree";
import { blockPath, presetPath } from "../issue-address";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { lineWordsRaw, type TreeNode } from "../issue-tree";
import { NodeGlyph } from "../NodeGlyph";
import { NodeEdges, useRowOnScreen, useViewRowOnScreen } from "../NodeRow";
import { shortDay } from "../node-time";
import { useIssueNames } from "../one-line";
import type { OutlineReads } from "../outline-reads";
import { useTakeOutlineRequest } from "../outline-request";
import { useOutlineWriter } from "../outline-writer";
import { editNote, noteAfterDraw, type OwnAct } from "../own-act";
import { authorText, KEY_REPORTS, pageChrome } from "../page-structure";
import {
  authorKind,
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  nodeStateWord,
  SPEC_WORDS,
  STATE_LINES,
  sentenceCase,
} from "../page-words";
import { usePressFocus } from "../press-focus";
import { RowText, useOutOfTabOrder } from "../RowText";
import { abortOnReaderAct } from "../reader-acts";
import { useStandingRow } from "../readers-row-landing";
import {
  type ReaderRow,
  type RowDrawing,
  useOfferDrawings,
  useWriteEntry,
} from "../readers-row-record";
import { ROWS_PENDING_ATTRIBUTE, rowsForLanding, rowsThrough } from "../row-chunks";
import { FailedReadLine } from "../slots/failed-read-line";
import { specSummary } from "../spec-summary";
import { treeContext } from "../target-naming";
import {
  type FocusedRowNote,
  focusedRowIn,
  focusedRowNote,
  focusIsLoose,
  nearestRowIn,
  nodeRowSelectorOf,
  TAB_STOP_ROW,
} from "../tree-focus";
import type { DrawnRow } from "../tree-fold";
import { rowKeyOf } from "../tree-keys";
import { type LineRead, useLineRefusals } from "../useLineRefusals";
import { nodeEditable, type OnEditing, useNodeEditing } from "../useNodeEditing";
import { TALL_ROWS_FIRST_CHUNK, useRowChunks } from "../useRowChunks";
import { moveToRow, useTreeKeymap } from "../useTreeKeymap";
import {
  type FilterShown,
  FilterShownLine,
  type FilterState,
  stateIn,
  useFilterShown,
  useOfferFilter,
  useStateOn,
} from "../view-row-tools";
import { treeItemOf, useAddressLanding, useAddressStop } from "./address-landing";
import { holdWhereItStands } from "./hold-where-it-stands";
import { DECISION_BOX, focusedTreeItem, statementWordsAt } from "./pressed-words";
import { checksWords, type StatementChecks, statementChecks } from "./spec-checks";
import {
  nodesById,
  type SpecDecision,
  type SpecGroup,
  type SpecMark,
  type SpecParent,
  type SpecReading,
  type SpecRun,
  type SpecSaid,
  type SpecStatement,
  specDecidedBy,
} from "./spec-decided-by";
import { statementNumbers } from "./spec-index";
import {
  MARK_TONES,
  markToken,
  markWord,
  narrowedSpec,
  SPEC_STATES,
  specFilter,
  statementMarks,
} from "./spec-states";
import { treeRead } from "./tree-read";

/** What a key that folds, zooms, cycles or opens a branch does here, where the rows hold none:
 *  every statement is drawn whole (R2: "a filter draws every branch it kept open"). */
const NOTHING = (): void => {};

/** What a mark on draws while the marks are not held yet: no statement and no other row. */
const NO_READING: SpecReading = { groups: [], others: [] };

/** Where each group the heading line names starts (`heading-line.tsx`): each statement's row. */
const STATEMENT_HEADS = "[data-spec-body] [data-spec-statement]";

/**
 * The Spec filter's body (R5, R17, R22, R35; dispatch://INFRA-6968's design parts 5.2 and 5.4).
 *
 * It is one column of rows at the column's whole width. A header counts the statements the view
 * draws and how many stand in each of the four states, each by its word and its shape, which
 * are the legend's words too; it says once where no statement has a decision. The issue's three
 * sentences and the two rows under them follow, wherever the Contents pane does not stand to
 * hold them (root R8, part T's R13). Then the statements, in the spec's order, 24 px from the
 * next with a line between, a run of statements under one parent under that parent's heading
 * (its kind, author, day and first line). A statement's first line starts with its number in
 * bold, and at its right end stand its state, as a word with its shape, and its checks, as one
 * link to Verification at this statement that names both sets the coverage holds and the failed
 * ones ("18 checks (17 in child issues) · 1 failed", `spec-checks.ts`); its words wrap under them
 * at the row's whole width. Under its words stands one line for each decision that shaped it.
 *
 * A mark the reader turns on in the view row's Filter menu (`?state=`, design part 5) narrows the
 * body to the statements that carry it (`spec-states.ts`), and the header says what it shows;
 * the body hands that menu its four marks with their counts, and the heading line under the view
 * row its statements (`heading-line.tsx`), each by its number, its first line, its state and its
 * checks, which the line names once the statement's first line has scrolled above the view row.
 *
 * Which decision shaped which statement is `spec-decided-by.ts`, which is pure; this module
 * draws it. Each decision's line holds every part the model gives it: who decided, the question
 * it answers by its first sentence whole, also where the group's heading is that question (R5),
 * the person's answer's first sentence in quotes or "chose" and the options where they wrote
 * none, an agent's words' first line and "Unsure", the decision's state ("Kept by" with who kept
 * it), its author or "Author unknown", its day, "Changed since", and the link to the whole of
 * it. The focus on the line itself draws under it the person's whole answer as stored, or the
 * agent's whole words (R5), so a decision is whole in Decisions and one press away here (R2f).
 * Where other statements have a decision and this one has none, it says "No decision" at the
 * end of its words (R35). A statement's own words are drawn whole, with no limit of lines, with
 * the focus or without it (R6).
 *
 * It is the outline under the Spec filter, so it is one `role="tree"` named as the outline is,
 * with the outline's keys (`useTreeKeymap.ts`): the statements are its rows, the focused one is
 * its one tab stop, the arrows and `j`/`k` move between them, from a decision's line too, `w`
 * moves to a statement's first decision line, Escape from a line goes back to its statement, and
 * `f` steps through a statement's links - its checks' link among them, which opens the
 * Verification view on that statement. Enter, or a press on a statement's words, puts the caret at
 * the start of its words through the outline's editor, and Escape returns to the row. `r`
 * replies to a statement once a statement can be a target of the outline's writer, which the
 * body already passes to the keymap. The focus on a statement puts its facts in Details, as a row
 * of the outline does, and the focus on a decision's line puts that decision's. An address
 * naming a statement (`/spec#b-<block>`) puts the focus on it (R10, R19).
 *
 * A view of many statements draws the statements that fill two screens, as the tree lays them
 * out, in its first drawing, and the rest below them in chunks, each in a task of its own
 * (`useRowChunks`), the tree carrying `data-rows-pending` until every statement is drawn: drawn
 * at once, the statements of the largest issues held the main thread for seconds. The statement
 * an address or the Contents list names is drawn in the first drawing, with those before it, and
 * a key that moves to a statement not drawn yet draws through it first.
 */
export function SpecFilterBody({ reader, ...props }: SpecFilterBodyProps): ReactNode {
  const reads = useSpecReads(props.issue);
  const on = stateIn(SPEC_STATES, useStateOn());
  const list = useSpecList({ on, reader, reads, ...props });
  // The body draws the statements that fill two screens and the rest in chunks (`useRowChunks`),
  // which counts the statements the body holds when it is first drawn. A body first drawn with
  // none - its reads not answered yet, or answered with no statement - would count none, be done
  // at once, and draw the statements that arrive whole, in one task. So the body is drawn anew as
  // its first statement comes, when it has no row to lose, and chunks what it holds then.
  const [listed, setListed] = useState(false);
  if (!listed && list.rows.length > 0) setListed(true);
  return (
    <SpecBody key={listed ? "listed" : "empty"} {...props} list={list} on={on} reads={reads} />
  );
}

interface SpecFilterBodyProps {
  /** The reader's acts since they followed the address: a controller their first act aborts,
   *  which the stage starts once for each following (`StageSlot`'s `ReaderActsWatch`) and the
   *  landing reads, as the outline's does (`IssueTree`'s `addressActs`). None where the body is
   *  drawn without the stage, which then lands as where the reader made no act. */
  addressActs?: RefObject<AbortController | undefined>;
  /** The ids of the rows the filter draws only as context, drawn faint (R2, R32). */
  context: ReadonlySet<string>;
  /** What the first group's two rows count, or undefined while the tree may not be counted yet
   *  (`briefCounts`); the slot reads it from the page's tree (`slots/view-spec.tsx`). */
  counts: BriefCounts | undefined;
  /** What the body says where the filter's query left no statement. */
  emptyLine: string;
  /** Whether the page takes Escape from a row before the body is left: a filter by words to
   *  clear or the filter to turn off comes first in the key table's order
   *  (`slots/view-spec.tsx`). */
  holdsEscape: boolean;
  issue: IssueDetails;
  /** The names reads' line while they stand failed (`outline-reads.ts`'s `names`), which the
   *  slot passes from the page's tree: those reads are the tree's own, and the view draws from
   *  them too - the three sentences, and the name of every reference a plain line cites. Empty
   *  while they do not stand failed. */
  namesLine: OutlineReads["names"];
  /** Asks the page for the editor of the document a row is being edited in. */
  onEditing: OnEditing;
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws in the render that draws it
   *  (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a reference
   *  the page is asking for waits on the page's answer from a row's first render, rather than
   *  being read again by the row (R8). */
  published: PublishedReferences;
  /** Who is reading, so a decision of theirs reads as their own words (R34). */
  reader: string | undefined;
  /** What the entry of the reader's history records of the row they had there
   *  (`readers-row-record.ts`'s `recordedRowOf`): where the body draws that row, or one now
   *  standing where it stood (`useStandingRow`), it takes the landing, the focus and the tab stop
   *  before the node the address names (`useAddressLanding`). */
  readerRow?: ReaderRow;
  /** Whether every read the tree's rows come from has answered, with its data or with its
   *  failure (`useOutlineReads`'s `readsSettled`), which the node the address names waits on
   *  before it takes the focus (`reveal`). */
  readsSettled: boolean;
  /** What the page last asked of the outline: go to a node. The page acts on each ask once,
   *  whichever outline or body took it (`useTakeOutlineRequest`). */
  request?: OutlineRequest;
  /** The node the address names, which takes the focus and the tab stop once per following of
   *  the address (R19), unless the reader has acted since they followed it. */
  reveal?: string;
  /** The whole tree, which holds the asks, the decisions and each statement's checks. */
  root: TreeNode;
  /** The tree as the Spec filter leaves it (`presetView`). */
  view: TreeNode;
}

/** What `SpecFilterBody` hands the body it draws, beside the page's own props. */
interface SpecBodyProps extends Omit<SpecFilterBodyProps, "reader"> {
  /** The statements the body draws and the rows they make (`useSpecList`). */
  list: SpecList;
  /** The mark the reader narrowed the body to, in the view row's Filter menu (design part 5.2),
   *  which the address holds (`?state=`). */
  on: SpecMark | undefined;
  /** The reads the body draws from (`useSpecReads`). */
  reads: SpecReads;
}

/**
 * The reads the Spec body draws from, and whether each holds an answer. The body waits on the
 * reads of what it draws, and on no other, so a document it draws nothing from - the plan -
 * changes nothing here, whether its read is out or was refused. Each read is watched under the
 * key the page's tree fills (`useIssueTree.ts`) by an observer that sends no request of its own
 * (`treeRead`). A read is held where it holds an answer, never by its status: a read the page
 * asks again - on every event that names its key (`event-refresh.ts`) - keeps its answer while
 * it is out and when it fails, and what the body drew from that answer stands. A read that
 * stands failed - no answer held, and a fetch of it failed (`standsFailed`) - says so over the
 * tree, with a Retry that asks that read again, and its line stays, its Retry busy, while the
 * read runs again, until it answers. Each read's options are held, so its line can tell its key
 * (`useLineRefusals`): the spec's and the Verification document's blocks are read under a key of
 * another document's id once the issue names another.
 */
function useSpecReads(issue: IssueDetails): SpecReads {
  const spec = primarySpec(issue);
  const verification = roleDocument(issue, "verification");
  const coverageQuery = issueCoverageQuery(issue.key);
  const specBlocksQuery = artifactBlocksQuery(spec?.id ?? "");
  const resultsQuery = issueResultsQuery(issue.key);
  const checksQuery = artifactBlocksQuery(verification?.id ?? "");
  const decisionsQuery = issueDecisionsQuery(issue.key, true);
  const asksQuery = issueAsksQuery(issue.key);
  const coverageRead = useQuery(treeRead(coverageQuery));
  const specBlocksRead = useQuery(treeRead(specBlocksQuery));
  const resultsRead = useQuery(treeRead(resultsQuery));
  const checksRead = useQuery(treeRead(checksQuery));
  const decisionsRead = useQuery(treeRead(decisionsQuery));
  const asksRead = useQuery(treeRead(asksQuery));
  // One predicate per read: whether it holds an answer. Every part of the body that says what
  // decided a statement or how it stands - each decision's line and the line saying none did,
  // the line under a statement, the runs, the mark, and what `w` and `q` report - reads the
  // predicates of the reads it draws from, and draws or reports nothing while one of them is not
  // held, rather than an absence that may be false. A document the issue does not name has no
  // blocks to wait for.
  const coverageHeld = coverageRead.data !== undefined;
  // The spec's blocks are its statements and its summary.
  const specBlocksHeld = spec === undefined || specBlocksRead.data !== undefined;
  const resultsHeld = resultsRead.data !== undefined;
  // The Verification document's blocks put each check under the statement it serves.
  const verificationBlocksHeld = verification === undefined || checksRead.data !== undefined;
  const decisionsHeld = decisionsRead.data !== undefined;
  // The asks read brings a person's answer, which their decision is drawn by, the answered
  // question a statement hangs under, which heads its run (`spec-decided-by.ts`), and the open
  // questions `q` goes to (`tree-keys.ts`'s `nextQuestion`).
  const asksHeld = asksRead.data !== undefined;
  return {
    asks: { options: asksQuery, read: asksRead },
    asksHeld,
    checks: { options: checksQuery, read: checksRead },
    coverage: { options: coverageQuery, read: coverageRead },
    // What decided each statement comes from the decisions read and the asks read: until both
    // are held a statement that draws no decision's line may yet have one, so nothing says that
    // none did.
    decidedHeld: decisionsHeld && asksHeld,
    decisions: { options: decisionsQuery, read: decisionsRead },
    // Each statement's mark is how its checks stand, each at the commit the server names for it,
    // as the Verification filter reads it (`statement-state.ts`): from the results, the
    // coverage, and the Verification document's blocks. Before all three are held a mark would
    // say Unknown or no check of a statement that is Met, so none is drawn until they are.
    marked: resultsHeld && coverageHeld && verificationBlocksHeld,
    results: { options: resultsQuery, read: resultsRead },
    specBlocks: { options: specBlocksQuery, read: specBlocksRead },
    // The statements come from the spec's blocks and their coverage: until both are held the
    // body cannot say the issue holds no statement.
    statementsHeld: specBlocksHeld && coverageHeld,
  };
}

/** One read the Spec body draws from, by the options it is watched under. */
interface SpecRead<T> {
  readonly options: { readonly queryKey: QueryKey };
  readonly read: UseQueryResult<T>;
}

/** The reads the Spec body draws from (`useSpecReads`), each with whether it holds an answer
 *  where the body waits on it. */
interface SpecReads {
  readonly asks: SpecRead<unknown>;
  readonly asksHeld: boolean;
  readonly checks: SpecRead<unknown>;
  readonly coverage: SpecRead<unknown>;
  /** Whether what decided each statement is held: the decisions read and the asks read. */
  readonly decidedHeld: boolean;
  readonly decisions: SpecRead<IssueDecisions>;
  /** Whether each statement's mark can be told: the results, the coverage and the Verification
   *  document's blocks are held. */
  readonly marked: boolean;
  readonly results: SpecRead<IssueCheckResults>;
  readonly specBlocks: SpecRead<unknown>;
  /** Whether the statements can be counted: the spec's blocks and the coverage are held. */
  readonly statementsHeld: boolean;
}

/** The statements the Spec body draws, in the order they are drawn, as `useSpecList` reads them
 *  from the tree, the decisions and the results. */
interface SpecList {
  /** The statements under each parent, narrowed by the mark that is on. */
  readonly groups: readonly SpecGroup[];
  /** Every row the filter kept that is no statement. */
  readonly others: readonly TreeNode[];
  /** What decided each statement, before a mark narrows it. */
  readonly reading: SpecReading;
  /** Each row's key, by its node's id. */
  readonly rowKeys: ReadonlyMap<string, string>;
  /** The statements in the order they are drawn, which is the order the keys move through them,
   *  and after them every other row the filter kept. */
  readonly rows: readonly DrawnRow[];
  /** The nodes of those rows. */
  readonly statements: readonly TreeNode[];
}

/**
 * The statements the body draws: what decided each (`specDecidedBy`), narrowed by the mark the
 * reader turned on, as rows. What a reference a plain line cites is named by - in a quote, a
 * question, a group's heading - the names the page published, as a row of the outline names it
 * (`referenceStandIns`, `useIssueNames`); and how this issue addresses a node is the one rule
 * the tree was built with, so a `shaped` tie resolves to the node it names (`tree-drafts.ts`'s
 * `treeContext`). Each statement's mark waits on the reads it comes from (`marked`), so until
 * they are held a mark on draws no statement rather than the wrong ones.
 */
function useSpecList({
  issue,
  on,
  reader,
  reads: { asksHeld, decisions, marked, results },
  root,
  view,
}: {
  issue: IssueDetails;
  on: SpecMark | undefined;
  reader: string | undefined;
  reads: SpecReads;
  root: TreeNode;
  view: TreeNode;
}): SpecList {
  const lineNames = useIssueNames(issue.key);
  const nodeIdOf = useMemo(() => treeContext({ issue }).nodeIdOf, [issue]);
  const reading = useMemo(
    () =>
      specDecidedBy({
        asksHeld,
        checks: results.read.data?.checks ?? [],
        decisions: decisions.read.data,
        lineNames,
        nodeIdOf,
        reader,
        root,
        view,
      }),
    [asksHeld, decisions.read.data, lineNames, nodeIdOf, reader, results.read.data, root, view]
  );
  const { groups, others } = useMemo(
    () => (on === undefined ? reading : marked ? narrowedSpec(reading, on) : NO_READING),
    [marked, on, reading]
  );
  const statements = useMemo(
    () => [
      ...groups.flatMap((group) =>
        group.runs.flatMap((run) => run.statements.map((statement) => statement.node))
      ),
      ...others,
    ],
    [groups, others]
  );
  const { rows, rowKeys } = useMemo(() => {
    const rows = statements.map((node) => ({ level: 1, node, trail: [] }));
    const rowKeys = new Map(rows.map((row) => [row.node.id, rowKeyOf(row)]));
    return { rows, rowKeys };
  }, [statements]);
  return { groups, others, reading, rowKeys, rows, statements };
}

function SpecBody({
  addressActs,
  context,
  counts,
  emptyLine,
  holdsEscape,
  issue,
  list: { groups, others, reading, rowKeys, rows, statements },
  namesLine,
  on,
  onEditing,
  published,
  readerRow,
  reads,
  readsSettled,
  request,
  reveal,
  root,
  view,
}: SpecBodyProps): ReactNode {
  const navigate = useWriteEntry();
  const {
    asks,
    asksHeld,
    checks,
    coverage,
    decidedHeld,
    decisions,
    marked,
    results,
    specBlocks,
    statementsHeld,
  } = reads;
  // Each line of the reads that stand failed (`standsFailed`), in the page's words for such a
  // read (`STATE_LINES`), under the key it is drawn by: the coverage's and the spec's blocks' as
  // the statements', the results' and the Verification document's blocks' as the results', which
  // leave every statement unmarked alike, then the decisions' and the asks', in the outline's
  // words for those two reads. A line stays, its Retry busy, while a read of it that stands
  // failed runs again, until the read answers. A line's Retry asks again the reads of that line
  // that stand failed (`failed`), and no other, and none of them while it is read again already.
  // Each read of a line is paired with its key's hash (`lineRead`), and each line carries the
  // refusals of its reads it has counted while the body lives, each once under its key
  // (`useLineRefusals`), which keys its alert, whether it stands, which draws it, and whether it
  // speaks.
  // The names reads' line (`namesLine`) comes after all of these, as the outline draws it
  // last (`outline-reads.ts`): the tree reads the names last, once no read it is built from is
  // still out, and gives that line's state itself.
  const lines = [
    {
      line: "statements",
      message: STATE_LINES.statements_unreadable,
      reads: [
        lineRead(coverage.options, coverage.read),
        lineRead(specBlocks.options, specBlocks.read),
      ],
    },
    {
      line: "results",
      message: STATE_LINES.spec_results_unreadable,
      reads: [lineRead(results.options, results.read), lineRead(checks.options, checks.read)],
    },
    {
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      reads: [lineRead(decisions.options, decisions.read)],
    },
    {
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      reads: [lineRead(asks.options, asks.read)],
    },
  ] as const;
  const counted = useLineRefusals(lines.map(({ reads }) => reads));
  const unreadable = lines
    .map((group, at) => ({
      ...group,
      failed: group.reads.flatMap(({ failing, read }) => (failing ? [read] : [])),
      refusals: counted[at].refusals,
      speaks: counted[at].speaks,
      stands: counted[at].stands,
    }))
    .filter(({ stands }) => stands);
  // What a reference a plain line cites is named by - in the three sentences - the names the
  // page published, as a row of the outline names it (`referenceStandIns`, `useIssueNames`).
  const lineNames = useIssueNames(issue.key);
  // Where the Contents pane stands it holds the three sentences, and root R8 draws them once
  // (design part 5.2).
  const paneStands = usePaneStands();
  // The mark of each statement the view draws, once each, which the header and the view row's
  // Filter control count; their count is the header's number of statements.
  const drawnMarks = useMemo(() => statementMarks(reading), [reading]);
  // What the body hands the view row's Filter control (`spec-states.ts`): the four marks, with
  // how many statements carry each once the marks are held, and the words of what it shows
  // while one is on, which its header says.
  const filter = useMemo(() => specFilter(marked ? drawnMarks : undefined), [drawnMarks, marked]);
  useOfferFilter(filter);
  const filterWords = useFilterShown(filter, on);
  // Whether any statement the view draws has a decision drawn for it: where one has, a statement
  // with none says so at its end; where none has, the header says it once (R35, root R10). Only
  // once what decided each statement is held (`decidedHeld`).
  const anyDecided = useMemo(
    () =>
      reading.groups.some((group) =>
        group.runs.some(
          (run) =>
            run.decision !== undefined ||
            run.statements.some((statement) => statement.alsoShapedBy.length > 0)
        )
      ),
    [reading]
  );
  // What each statement's checks' link counts (`spec-checks.ts`), read from the whole tree.
  const checksOf = useMemo(() => statementChecks(root), [root]);
  // The groups the heading line names (`heading-line.tsx`): each statement drawn, by its number,
  // its first line, its mark's word once the marks are held, and its checks' link's words.
  const numbers = useMemo(() => statementNumbers(root), [root]);
  const headings = useMemo<HeadingGroups>(
    () => ({
      heads: STATEMENT_HEADS,
      idOf: (head) => head.dataset.nodeId,
      words: new Map(
        groups.flatMap((group) =>
          group.runs.flatMap((run) =>
            run.statements.map((statement): [string, HeadingWords] => {
              const number = numbers.get(statement.node.id);
              const checks = checksOf.get(statement.node.id);
              return [
                statement.node.id,
                {
                  counts: [
                    ...(marked
                      ? [
                          {
                            key: "mark",
                            tone: MARK_TONES[statement.mark],
                            words: sentenceCase(markWord(statement.mark)),
                          },
                        ]
                      : []),
                    ...(checks === undefined || checks.all === 0
                      ? []
                      : [
                          {
                            key: "checks",
                            words: checksWords(checks, marked)
                              .map((part) => part.words)
                              .join(""),
                          },
                        ]),
                  ],
                  lead: number === undefined ? undefined : String(number),
                  words: lineWordsRaw(statement.node),
                },
              ];
            })
          )
        )
      ),
    }),
    [checksOf, groups, marked, numbers]
  );
  useOfferHeadings(headings);
  const specSlug = primarySpec(issue)?.slug ?? "";
  const summary = useMemo(() => specSummary(root, specSlug), [root, specSlug]);
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const tree = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  // The decision's line that holds the focus itself, which draws the person's whole answer as
  // stored or the agent's whole words under it (R5), by its key (`lineKey`); undefined while the
  // focus is on a statement or on a control inside a line. The body holds it, as it holds the
  // focused statement, so a press defers both alike (`press`).
  const [openLine, setOpenLine] = useState<string | undefined>(undefined);
  // Where the tree's one tab stop rests, which outlives the focus leaving it (R9).
  const [stop, setStop] = useState<string | undefined>(undefined);
  // What a key reported when it had nowhere to go, and the row it was pressed on, which draws it
  // under its words until the reader moves on (the tester's F16, `NodeRow`'s `report`).
  const [report, setReport] = useState<{ readonly line: string; readonly row: string }>();
  const reportHere = useCallback((line: string) => {
    const row = focusedRowIn(tree.current)?.dataset.nodeId;
    setReport(line === "" || row === undefined ? undefined : { line, row });
  }, []);
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const admissions = useDocumentAdmissions();
  // The statement the reader last edited themselves, as the outline notes it (`IssueTree.tsx`'s
  // `ownAct`, `own-act.ts`'s `OwnAct`): the row's editor names the edited row at each edit of the
  // reader's that changes the document (`useNodeEditing.ts`'s `onOwnEdit`), with the row's block
  // as the edit left it, and the note holds the row's node, the words the edit left there
  // (`editWords`) and the view drawn then. A read that drops that row while the note lasts is the
  // reader's own doing (`heldRow`, below).
  const ownEdit = useRef<OwnAct | undefined>(undefined);
  const drawnView = useRef(view);
  drawnView.current = view;
  const noteEdit = useCallback((row: string, block: DisplayTree) => {
    const note = editNote(tree.current, row, block, drawnView.current);
    if (note !== undefined) ownEdit.current = note;
  }, []);
  const { edit, editing, stopEditing } = useNodeEditing({
    artifacts,
    container: tree,
    onEditing,
    onOwnEdit: noteEdit,
    onReport: reportHere,
  });
  // The statements in the view's order, whether drawn yet or not, which the record of the
  // reader's row is read from (`useOfferDrawings`); Spec draws no row in a group.
  const drawings = useMemo(() => rows.map(({ node }): RowDrawing => ({ id: node.id })), [rows]);
  useOfferDrawings(drawings);
  // The row the entry of the reader's history records they had there (`readerRow`), where the
  // view draws a row of it, else the statement now standing where it stood (`had`, its place in
  // `rows` `hadAt`; `useStandingRow`): coming back to the entry, the view lands on it before the
  // node the address names, as the outline does (`slots/body.tsx`), and it takes the tab stop as
  // the address's row does. The view lands on `landsOn`.
  const statementIds = useMemo(() => new Set(rows.map(({ node }) => node.id)), [rows]);
  const had = useStandingRow({
    acts: addressActs,
    draws: ({ id }) => statementIds.has(id),
    record: readerRow,
    settled: readsSettled,
    tree,
  });
  const hadAt = had === undefined ? -1 : rows.findIndex(({ node }) => node.id === had.readerRow);
  const landsOn = had?.readerRow ?? reveal;
  // The statements drawn now (`useRowChunks`): at a cold open the statements that fill two
  // screens, as the tree lays them out, and every statement up to the ones the page is taking
  // the reader to of its own accord - the one the address names and the one the Contents list
  // asked for - so the landing, the focus and the reader's place find their row in the first
  // frame, and the row the reader had with a first commit's rows below it, since its landing may
  // bring it to the column's top (`rowsForLanding`); the rest come in chunks, each in a task of
  // its own, below those. A key that goes to a statement not drawn yet draws through it first
  // (`chunks.drawThrough`). A statement is a tall card, so the first commit draws
  // `TALL_ROWS_FIRST_CHUNK` of them before it measures.
  const chunks = useRowChunks(
    rows.length,
    Math.max(
      rowsThrough(rows, [reveal, request?.id]),
      hadAt === -1 ? 0 : rowsForLanding(hadAt, window.innerHeight)
    ),
    tree,
    TALL_ROWS_FIRST_CHUNK
  );
  const drawnRows = useMemo(() => rows.slice(0, chunks.count), [chunks.count, rows]);
  const drawnStatements = useMemo(
    () => firstStatements({ groups, others }, chunks.count),
    [chunks.count, groups, others]
  );
  const editingRow = editing?.row;
  // A read can answer without the statement whose row holds the focus, and the row then leaves
  // the tree with the focus, which the browser drops to the page's body. Where the reader's own
  // edit dropped it - an edit that takes their filter's words out of the statement, which comes
  // back as the spec's blocks read again - the focus goes on to the row now at its place, as the
  // outline hands on a loss the reader caused (`IssueTree.tsx`'s `heldRow`): the note of the edit
  // (`ownEdit`) names the dropped row's node, and the drop uses the note up. The nearest row is
  // the one now at the dropped row's place, or the last where none is, and it takes the focus
  // only where nothing holds it (`focusIsLoose`), as a key's move gives it (`moveToRow`).
  // Any other drop leaves the focus on the page's body. The row is noted at every render, by its
  // key, its node and its place among the rows, as the focus stands once that render is drawn:
  // the render that drops the row no longer draws it, so where it stood is the render before's to
  // tell. The drop is read before the view drawn now decides whether the note lasts
  // (`noteAfterDraw`, decision 409), so the view that ends the note can still count a drop as the
  // reader's.
  //
  // When the filter or a read removes the edited row, release its document even if the focus
  // was already elsewhere. There is no row for Escape's focus restoration to find.
  const heldRow = useRef<FocusedRowNote | undefined>(undefined);
  useEffect(() => {
    const container = tree.current;
    const order = drawnRows.map((row) => rowKeyOf(row));
    const held = heldRow.current;
    const own = ownEdit.current;
    if (editingRow !== undefined && !order.includes(editingRow)) stopEditing();
    if (
      held !== undefined &&
      !order.includes(held.key) &&
      own !== undefined &&
      own.id === held.node &&
      focusIsLoose(container)
    ) {
      ownEdit.current = undefined;
      const nearest = nearestRowIn(container, order, held.index);
      if (nearest !== null) moveToRow(nearest);
    }
    ownEdit.current = noteAfterDraw(ownEdit.current, view, editingRow);
    heldRow.current = focusedRowNote(container, order);
  }, [drawnRows, editingRow, stopEditing, view]);
  const takeFocus = useCallback(
    (node: TreeNode) => {
      setFocused(node.id);
      setOpenLine(undefined);
      setStop(node.id);
      // A move to a statement is the reader going on from what a key reported.
      setReport((held) => (held?.row === node.id ? held : undefined));
      setFocusedNode(focusedNodeOf(node));
    },
    [setFocusedNode]
  );
  // Each node of the whole tree by its id, at its first placement: the node a decision's line is
  // drawn as, which Details draws while the line holds the focus, and who kept it.
  const nodes = useMemo(() => nodesById(root), [root]);
  // The focus on a decision's line is the reader reading that decision: the statement it stands
  // under draws the focused look no longer, and Details draws the node the line is drawn as. The
  // tab stop stays on the last statement (R9). `open` is the line's key where the line itself has
  // the focus, which draws what only the focus draws under it.
  const takeLine = useCallback(
    (decision: SpecDecision, open: string | undefined) => {
      setFocused(undefined);
      setOpenLine(open);
      setReport(undefined);
      const node = nodes.get(decisionId(decision));
      setFocusedNode(node === undefined ? undefined : focusedNodeOf(node));
    },
    [nodes, setFocusedNode]
  );
  // Who kept a decision that stands kept, as the tree's node of it holds them, which its line
  // names after "Kept by", as a row of the outline does (`NodeRow.tsx`).
  const keptByOf = useCallback(
    (decision: SpecDecision): Actor | undefined => nodes.get(decisionId(decision))?.keptBy,
    [nodes]
  );
  // R7 under a press, as the outline holds it (`usePressFocus`). A press focuses what it lands
  // on as it goes down, before it ends, so whatever the focus draws would come and go under the
  // pointer while the press is held: a line taking the focus would draw a person's whole answer
  // under it, and the line the focus left would take its own away, so what stood under the
  // pointer would move off it and the press would end on something else, following no link
  // (review 5928280634 on pull request 4234). So the focus a press gives a statement or a line -
  // any focus inside it, a link's included - is taken once the press is over, and only while that
  // statement or line still holds the focus; a key's move takes it at once. Each item is the
  // statement's element or the line's box, which says whether it still holds the focus, with what
  // taking the focus does for it.
  type ItemFocus = {
    readonly item: HTMLElement;
    readonly take: () => void;
  };
  // The active press hold's guarded re-read (`holdWhereItStands`), written on click and taken
  // once the press's focus settles so any placing after `take()` counts as where the item stands.
  const pressReadPlacement = useRef<(() => void) | undefined>(undefined);
  const [readPressPlacement, setReadPressPlacement] = useState<(() => void) | undefined>();
  // The rows' layout effects run before this one, so their placing belongs to the press.
  useLayoutEffect(() => readPressPlacement?.(), [readPressPlacement]);
  const press = usePressFocus<ItemFocus>(
    (focus) => {
      const readPlacement = pressReadPlacement.current;
      pressReadPlacement.current = undefined;
      focus.take();
      if (readPlacement !== undefined) setReadPressPlacement(() => readPlacement);
    },
    ({ item }) => item.contains(document.activeElement)
  );
  const focusItem = useCallback(
    (item: HTMLElement, take: () => void) => press.focus({ item, take }),
    [press]
  );
  const focusStatement = useCallback(
    (item: HTMLElement, node: TreeNode) => focusItem(item, () => takeFocus(node)),
    [focusItem, takeFocus]
  );
  const focusLine = useCallback(
    (item: HTMLElement, decision: SpecDecision, open: string | undefined) =>
      focusItem(item, () => takeLine(decision, open)),
    [focusItem, takeLine]
  );
  // The focus leaving the body gives the panel back to the issue's own facts, unless it went
  // to Details, where a reader reads the node's: the outline's own rule (`useReleaseFocus`).
  // Keep the row's facts while its editor moves onto the row or the reader presses in Details.
  const leave = useCallback(() => {
    setFocused(undefined);
    setOpenLine(undefined);
  }, []);
  const releaseFocus = useReleaseFocus({ editing: editing !== undefined, onLeave: leave });
  // Puts the focus on the statement or the other row that draws node `id`, as the outline moves
  // to a row (`moveToRow`), which brings it on screen where it already holds the focus, or else
  // on the first line of the decision `id`. A statement not drawn yet, or the one a decision's
  // line stands under, is drawn first, with every statement before it.
  const goTo = useCallback(
    (id: string): boolean => {
      const find = (): HTMLElement | null =>
        treeItemOf(tree.current, id) ??
        tree.current?.querySelector<HTMLElement>(`[data-decision-line="${CSS.escape(id)}"]`) ??
        null;
      let target = find();
      if (target === null) {
        const row = rows.findIndex((one) => one.node.id === id);
        const place = row === -1 ? statementUnderDecision(groups, id) : row;
        if (place !== -1) {
          chunks.drawThrough(place);
          target = find();
        }
      }
      if (target !== null) moveToRow(target);
      return target !== null;
    },
    [chunks.drawThrough, groups, rows]
  );
  // `w` on a statement, or inside one: the focus goes to its first decision's line, which is the
  // decision the model names first for it, whichever decision the tree's order names first
  // (`decisionBehind` can name one that only informed it, or one that was replaced); a statement
  // no decision shaped says so at the statement (R5, R35) once what decided each statement is
  // held, and says nothing before that, since a line may yet be drawn. False where the focus is
  // on no statement, which leaves the key to the keymap.
  const toOwnDecision = useCallback((): boolean => {
    const container = tree.current;
    const statement = document.activeElement?.closest<HTMLElement>("[data-spec-statement]");
    if (container === null || statement == null || !container.contains(statement)) return false;
    const line = statement.querySelector<HTMLElement>("[data-decision-line]");
    if (line !== null) moveToRow(line);
    else reportHere(decidedHeld ? KEY_REPORTS.no_decision : "");
    return true;
  }, [decidedHeld, reportHere]);
  // What the page asked for, each ask taken once by whichever outline or body the page drew when
  // it came (`useTakeOutlineRequest`), so a body drawn again - the view turned off and on - does
  // not move the reader for an ask already acted on. An ask goes only to a statement's row,
  // never to a decision's line: a line can carry the answered ask's id, which a Contents entry
  // names.
  const takeRequest = useTakeOutlineRequest();
  useEffect(() => {
    if (request === undefined || !takeRequest(request) || request.id === undefined) return;
    tree.current?.querySelector<HTMLElement>(nodeRowSelectorOf(request.id))?.focus();
  }, [request, takeRequest]);
  // An address that names a row puts the focus on it once every read the tree's rows come from
  // has settled (`useAddressLanding`), looking again each time the statements the view draws
  // change, and the landing's hold keeps it on screen while the page grows above it - with the
  // statements, which the coverage read draws (`tree-drafts.ts`'s `addRequirements`), or the
  // spec's blocks where they answer first, and with what the page draws after the reads (the
  // names, the cuts once measured). The row the reader had takes the address's place where the
  // entry records one, and the landing gives them that row and their place back.
  const drawn = useMemo(() => drawnRows.map(({ node }) => node.id).join(" "), [drawnRows]);
  const landingHold = useAddressLanding({
    acts: addressActs,
    drawn,
    id: readsSettled ? landsOn : undefined,
    readerRow: had,
    tree,
  });

  // Hold a tree item where it stands until the next act, so reads that draw rows above it cannot
  // push it out of view (`holdWhereItStands`). A key starts a hold at keyup only where the page
  // answered it - its keydown's default was prevented, by the keymap or by the tree's own `w` -
  // so End on the last row still holds it while Page Down, Space and Page Up, which the
  // browser answers, start no hold. The native keydown event is kept until the matching keyup
  // because the keymap's window listener runs after React's handler, so `defaultPrevented` is
  // final only by then. A press can hold the item it clicked if that item has focus. Tab and a
  // press outside an item start no hold. The editor places its own caret, so its row starts no
  // hold either. The hold replaces the address's landing in `landingHold`.
  const keyInTree = useRef<globalThis.KeyboardEvent | undefined>(undefined);
  const holdFocusedItem = (item: HTMLElement) => {
    if (editingRow !== undefined && item.dataset.rowKey === editingRow) return;
    return holdWhereItStands(item, landingHold);
  };
  const pressedWords = useRef<HTMLElement | null>(null);
  // A press on words already on screen gives the row focus without placing it, even
  // if it selects text or opens no editor. The next reader act restores normal placing.
  const [wordsPressRow, setWordsPressRow] = useState<string | undefined>(undefined);
  const wordsPressActs = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => wordsPressActs.current?.abort(), []);

  useTreeKeymap({
    container: tree,
    editing: editing !== undefined,
    holdsEscape,
    onCycle: NOTHING,
    onDrawThrough: chunks.drawThrough,
    onEdit: edit,
    onEditEnd: stopEditing,
    onFold: NOTHING,
    onPin: NOTHING,
    // The keymap's `q` and `w` say where they could not go only while its one `readsHeld` flag
    // holds. `q` walks the open questions, which the asks read brings, so the flag is
    // `asksHeld`; `w` walks the decisions, so its report waits on the decisions read as well,
    // here (`decidedHeld`, which holds only where `asksHeld` does). This filter tells `w`'s
    // report by its words because the keymap holds that one flag for every key; it goes once
    // the keymap takes a flag per key, when `w`'s flag is `decidedHeld`.
    onReport: (line) => reportHere(line === KEY_REPORTS.no_decision && !decidedHeld ? "" : line),
    // `q` and `w` reach here with the node the keymap found: the next open question, or the
    // decision behind the focused row. Where the view draws a row or a line for it the focus
    // goes there, and a decision named from a statement is that statement's own first line's to
    // answer, as the tree's key handler answers a `w` it takes first. Where the view draws
    // nothing for it - an open question no address named, a decision that shaped no statement
    // the view draws - the key goes to it in the conversation (`conversationPath`), which opens
    // the outline there with the focus on it. Until the decisions and asks reads answer, a
    // decision with no line may yet have one, and the key does nothing. The node's kind comes
    // from the tree the keymap found it in, not the body's decisions read.
    onReveal: (id) => {
      const node = nodes.get(id);
      const decided = node?.type === "decision";
      if (decided && toOwnDecision()) return;
      if (goTo(id)) return;
      if (decided && !decidedHeld) return;
      const path = node === undefined ? undefined : conversationPath(node);
      if (path !== undefined) navigate(path);
    },
    onZoom: NOTHING,
    readsHeld: asksHeld,
    rows,
    // The whole tree, which `q` walks for the next open question, and `w` on a row that is no
    // statement for the decision behind it (`tree-keys.ts`'s `decisionBehind`).
    root,
    writer,
    zoom: undefined,
  });

  // The tree's one tab stop: the row the focus last rested on (R9), else the row the view lands
  // on once the reads have settled - the row the reader had, else the row the address names -
  // where the reader has not acted since they followed the address, else the first statement.
  // The address's row is the tab stop from the render that lands on it, as the Plan view's is:
  // the stage gives a focus that rests on nothing to the tab-stop row as that render is drawn
  // (`slots/stage.tsx`), before the landing's frame, and a landing whose row lost the focus to
  // another row by then leaves the focus there (`landOnRow`). Whether the reader has acted since
  // the following is read in the render that first finds the address's row in that following,
  // and held for the rest of it, under the key the landing takes (the following and the row,
  // `addressStop`): for a reader who acted the landing does nothing, but the stage still gives a
  // focus they left on nothing - a turn of the wheel, or a key pressed on the page, before any
  // statement was drawn - to the tab-stop row as the statements come, where the address's row
  // would take it off screen; the first statement takes it instead. An act aborts `addressActs`
  // and draws nothing, so a tab stop that read it at every render would move at whatever render
  // came next. A row the reader moved to holds the tab stop itself (`stop`).
  const addressed = readsSettled ? statements.find((node) => node.id === landsOn) : undefined;
  const addressStop = useAddressStop(addressActs, addressed?.id);
  const tabStop =
    stop !== undefined && statements.some((node) => node.id === stop)
      ? stop
      : (addressStop ?? statements[0]?.id);
  const rowProps = (node: TreeNode): SpecRowProps => {
    const rowKey = rowKeys.get(node.id);
    const place = documentOfNode(node.id, artifacts);
    return {
      editable: nodeEditable(place, issue.closed_at !== null, admissions),
      editing: editing !== undefined && editing.row === rowKey ? editing.artifactId : undefined,
      focused: focused === node.id,
      onFocus: focusStatement,
      ...(report?.row === node.id ? { report: report.line } : {}),
      rowKey,
      tabStop: tabStop === node.id,
    };
  };
  const drawnGroupKeys = groupKeys(drawnStatements.groups);
  const drawnBody = (
    <div className="mt-3.5 mb-[120px] flex w-full min-w-0 flex-col" data-spec-body="">
      {/* Each line of the reads that stand failed, in the page's words, as every view drawn in
          the stage says one (`FailedReadLine`): over the tree and never in it, since an alert
          inside a tree would break the tree's own structure of rows. The view's own reads'
          lines come first, and the names reads' line last, as the outline draws it. The stage
          gives a focus left on nothing to a line's Retry where the view draws no row, and moves
          it on to the next line, the tab-stop row or the tree as a line that held it leaves
          (`slots/stage.tsx`). */}
      {unreadable.map(({ failed, line, message, refusals, speaks }) => (
        <FailedReadLine
          // Which failure the line says, which keys its alert: the refusals of the line's reads
          // that stand failed that the line has counted while the body lives, each once under
          // its key (`useLineRefusals`). That count rises by one for each refusal new to the line
          // and never falls, so the line says its failure again exactly for a new refusal:
          // neither a run that ends with no new refusal, as one paused while the browser is
          // offline does, nor a read back on a key whose refusal the line counted says it again.
          failure={refusals}
          key={line}
          message={message}
          onRetry={() => {
            for (const read of failed) if (!read.isFetching) void read.refetch();
          }}
          retrying={failed.every((read) => read.isFetching)}
          // Whether the line speaks (`useLineRefusals`): a line that stands again for refusals
          // it counted draws without speaking, since it said them as it counted them.
          speaks={speaks}
        />
      ))}
      {namesLine.map((line) => (
        <FailedReadLine
          // The names reads' count of failures (`NamesFailure.failure`), which changes only with
          // a new failure, and their Retry, which asks again each of them that holds no answer.
          failure={line.failure}
          key={line.key}
          message={line.message}
          onRetry={line.retry}
          retrying={line.retrying}
          speaks={line.speaks}
        />
      ))}
      {/* The view's header (design part 5.2): how many statements it draws and how many stand
          in each state, by its word and its shape, once they are read; once, where no statement
          has a decision, that none has; and what it shows while a mark of the view row's
          Filter menu is on (design part 5). It scrolls away with the page. */}
      {statementsHeld && drawnMarks.length > 0 ? (
        <SpecHeader
          noDecision={decidedHeld && !anyDecided}
          shown={filterWords}
          statements={drawnMarks.length}
          states={filter.groups[0].states}
        />
      ) : null}
      {/* The issue's three sentences and the two rows under them, the first group, as part J
          draws them, wherever the Contents pane does not stand to hold them (root R8, part T's
          R13). */}
      {paneStands ? null : (
        <div className="mb-3 min-w-0">
          <IssueThreeThings
            counts={counts}
            issueKey={issue.key}
            lineNames={lineNames}
            look="spec"
            // The sentences come with the batched names read, which waits until no read of the
            // tree is still out (`slots/contents.tsx`).
            summary={summary}
          />
        </div>
      )}
      {/* The outline the page draws under the Spec filter, which is this body's one column of
          statements: one tree, named as the tree every other filter draws, so a reader meets one
          outline on every address (R2, `IssueTree.tsx`). Its items are each statement, and each
          decision's line inside it, which is what the focus moves between (R5's `w`); the
          layout between them carries no role of its own. */}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        data-spec-tree=""
        onBlur={releaseFocus}
        onClick={(event) => {
          const item = focusedTreeItem(event.currentTarget);
          const words = pressedWords.current;
          pressedWords.current = null;
          if (item === null || !(event.target instanceof Node) || !item.contains(event.target)) {
            return;
          }
          const rowKey = item.dataset.rowKey;
          // A press on the focused statement's words opens its editor as Enter does, with the
          // caret at the start of its words; a drag that selected words opens none, and the
          // selection stays.
          if (
            event.detail > 0 &&
            words !== null &&
            words === statementWordsAt(event.target) &&
            window.getSelection()?.isCollapsed !== false &&
            rowKey !== undefined &&
            rowKey !== editingRow &&
            document.activeElement === item
          ) {
            const node = rows.find((row) => row.node.id === item.dataset.nodeId)?.node;
            if (node === undefined) return;
            // Run after the press focus settles and the outline releases any edit the press
            // left. A link or control never supplies a words box here.
            window.setTimeout(() => {
              if (document.activeElement !== item || !item.contains(words)) return;
              reportHere("");
              edit(rowKey, node);
            }, 0);
            return;
          }
          pressReadPlacement.current = holdFocusedItem(item);
        }}
        // A focus on the tree itself - the page's `t s` lands here - goes on to the tab-stop
        // row; where the view draws no row it stays here.
        onFocus={(event) => {
          if (event.target !== event.currentTarget) return;
          event.currentTarget.querySelector<HTMLElement>(TAB_STOP_ROW)?.focus();
        }}
        // The key a statement answers before the keymap does (`useTreeKeymap.ts` listens on the
        // window, after this): `w`, to its first decision's line. From a line, which stands
        // inside its statement's row, the keymap's own keys move on through the rows. Keep each
        // non-Tab keydown's native event so `onKeyUp` can read whether the page prevented its
        // default.
        onKeyDown={(event) => {
          keyInTree.current = event.key === "Tab" ? undefined : event.nativeEvent;
          if (
            event.target instanceof HTMLElement &&
            (event.target.isContentEditable || event.target.matches("input, select, textarea"))
          ) {
            return;
          }
          if (bareKey(event) === "w" && toOwnDecision()) event.preventDefault();
        }}
        onKeyUp={(event) => {
          const down = keyInTree.current;
          if (down?.key !== event.key) return;
          keyInTree.current = undefined;
          if (!down.defaultPrevented) return;
          const item = focusedTreeItem(event.currentTarget);
          if (item !== null) holdFocusedItem(item);
        }}
        // A press in the tree, whose focus a statement or a decision's line takes once the press
        // is over (`press`). A press on what is no item - a group's heading, the space between
        // statements - leaves the focus where it was: the tree would take it as their nearest
        // focusable box and hand it on to the tab-stop row, moving the reader and the page to a
        // statement they did not press.
        onMouseDown={(event) => {
          pressReadPlacement.current = undefined;
          press.onMouseDown();
          const words =
            event.button === 0 && !event.defaultPrevented ? statementWordsAt(event.target) : null;
          pressedWords.current = words;
          const row = words?.closest<HTMLElement>("[data-spec-statement]")?.dataset.nodeId;
          wordsPressActs.current?.abort();
          wordsPressActs.current =
            row === undefined ? undefined : abortOnReaderAct(() => setWordsPressRow(undefined));
          setWordsPressRow(row);
          if (
            event.target instanceof Element &&
            event.target.closest('[role="treeitem"]') === null
          ) {
            event.preventDefault();
          }
        }}
        // Marks the tree while chunks of statements are still to come (`useRowChunks`), which a
        // browser row that reads the rows waits out (`row-chunks.ts`'s `ROWS_PENDING`).
        {...(chunks.pending ? { [ROWS_PENDING_ATTRIBUTE]: "" } : {})}
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {drawnStatements.groups.map((group, at) => (
          <Group
            drawStatement={(statement, head, first) => (
              <Statement
                {...rowProps(statement.node)}
                checks={checksOf.get(statement.node.id)}
                context={context.has(statement.node.id)}
                first={first}
                head={head}
                key={statement.node.id}
                keptByOf={keptByOf}
                marked={marked}
                noDecision={
                  decidedHeld &&
                  anyDecided &&
                  head === undefined &&
                  statement.alsoShapedBy.length === 0
                }
                number={numbers.get(statement.node.id)}
                onLineFocus={focusLine}
                openLine={openLine}
                statement={statement}
                wordsPress={wordsPressRow === statement.node.id}
              />
            )}
            group={group}
            key={drawnGroupKeys[at]}
          />
        ))}
        {drawnStatements.others.map((node) => (
          <OtherRow {...rowProps(node)} key={node.id} node={node} />
        ))}
      </div>
      {statementsHeld && (on === undefined || marked) && statements.length === 0 ? (
        // What the page says where the filter's query matched nothing under the issue, in the
        // words the outline says it in (`IssueTree.tsx`), or where the mark on leaves no
        // statement, in the words Verification says it in.
        <p className={`py-1 text-sm ${pageMutedText}`} data-spec-empty="" {...pageChrome}>
          {on === undefined ? emptyLine : EMPTY_STATE_LINES.verification_none}
        </p>
      ) : null}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/**
 * A read of a failed-read line as `useLineRefusals` counts it, paired with its key's hash
 * (`hashKey`) in one object: it is failing while it stands failed (`standsFailed`). `read` is the
 * read itself, which the line's Retry asks again.
 */
function lineRead<Read extends Parameters<typeof standsFailed>[0]>(
  options: { readonly queryKey: QueryKey },
  read: Read
): LineRead & { readonly read: Read } {
  return {
    errorUpdateCount: read.errorUpdateCount,
    failing: standsFailed(read),
    hash: hashKey(options.queryKey),
    read,
  };
}

/** The node a decision's line is drawn as: the decision node the tie came from where the tree
 *  holds it, else the node that holds the whole of it (`SpecDecision.node`, `id`). */
function decisionId(decision: SpecDecision): string {
  return decision.node ?? decision.id;
}

/**
 * `reading` cut to its first `count` statements, and the rows that are no statement after them
 * where the cut falls beyond every statement (`useRowChunks`, the rows the body draws now). A
 * group, a run and a statement before the cut are the reading's own, so the row of a statement
 * drawn in an earlier chunk is given the props it was; the group the cut falls in holds the
 * statements before it alone.
 */
function firstStatements({ groups, others }: SpecReading, count: number): SpecReading {
  let left = count;
  const cut: SpecGroup[] = [];
  for (const group of groups) {
    if (left <= 0) break;
    const runs: SpecRun[] = [];
    for (const run of group.runs) {
      if (left <= 0) break;
      const statements = run.statements.slice(0, left);
      left -= statements.length;
      runs.push(statements.length === run.statements.length ? run : { ...run, statements });
    }
    const whole =
      runs.length === group.runs.length && runs.every((run, at) => run === group.runs[at]);
    cut.push(whole ? group : { ...group, runs });
  }
  return { groups: cut, others: others.slice(0, Math.max(left, 0)) };
}

/**
 * The key of each of `groups`, in their order: a group under a parent is keyed by the parent's
 * id, and a group of the statements with no parent by how many such groups stand before it. No
 * key is read from a group's statements, so a statement put before a group's first - another
 * session's write before the spec's first statement, which the coverage read orders first
 * (`tree-drafts.ts`'s `addRequirements`) - keeps the group's key, and no statement that stays
 * in it is drawn again. Keyed by its first statement, the group was drawn whole again, the
 * statement that held the focus with it: the focus fell to the page's body, and the statement's
 * new element brought itself on screen, thousands of pixels off (open case 2b of
 * dispatch://INFRA-6968's design part 3.3).
 */
function groupKeys(groups: readonly SpecGroup[]): readonly string[] {
  let unparented = -1;
  return groups.map((group) => {
    if (group.parent !== undefined) return group.parent.id;
    unparented += 1;
    return `none:${unparented}`;
  });
}

/** The place among the body's rows of the statement under which the decision `id` has a line, or
 *  -1 where no statement draws one: the line is drawn with that statement's row, which is drawn
 *  when the rows are drawn through that place. */
function statementUnderDecision(groups: readonly SpecGroup[], id: string): number {
  let place = 0;
  for (const group of groups) {
    for (const run of group.runs) {
      for (const statement of run.statements) {
        const lines = run.decision === undefined ? [] : [run.decision];
        if ([...lines, ...statement.alsoShapedBy].some((line) => decisionId(line) === id)) {
          return place;
        }
        place += 1;
      }
    }
  }
  return -1;
}

/** The key `event` is as one of the keymap's single-key bindings reads it - a letter in lower
 *  case - or undefined where the keymap would read it otherwise: with a modifier held, in an
 *  input method's composition, or as the second key of a chord it is reading (`t k`). */
function bareKey(event: KeyboardEvent): string | undefined {
  if (
    event.defaultPrevented ||
    inputMethodKey(event) ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey ||
    appKeymap.pending() !== ""
  ) {
    return undefined;
  }
  return event.key.length === 1 ? event.key.toLowerCase() : event.key;
}

/** What opens a decision's line, which says who decided: an agent, a person, or the reader
 *  (R34). */
const SAID_WORDS: Readonly<Record<SpecSaid, string>> = {
  agent: SPEC_WORDS.said_agent,
  person: SPEC_WORDS.said_person,
  you: SPEC_WORDS.said_you,
};

/**
 * The view's header (design part 5.2): how many statements the view draws, then each of the four
 * states by its shape, how many statements stand in it once their marks are read, and its word -
 * the states the view row's Filter menu holds, with the same counts (`states`) - so the header
 * says what the legend said, since neither colour nor shape alone tells a reader what a state is
 * (R6); once, where no statement the view draws has a decision, that none has (R35, root R10);
 * and what the view shows while a mark of the Filter menu is on. It holds no control: the filter
 * by state is the view row's Filter control (design part 5).
 */
function SpecHeader({
  noDecision,
  shown,
  statements,
  states,
}: {
  noDecision: boolean;
  shown: FilterShown | undefined;
  statements: number;
  /** The four marks as the Filter menu draws them (`specFilter`), each with no count until the
   *  marks are read. */
  states: readonly FilterState[];
}): ReactNode {
  return (
    <div
      className={`mb-3 flex min-w-0 flex-col gap-1 text-sm leading-5 ${pageMutedText}`}
      data-spec-header=""
      data-view-header=""
    >
      <p className="flex flex-wrap items-center gap-x-3.5 gap-y-1">
        <span data-spec-count="">
          <span {...authorText}>{statements}</span>
          <span {...pageChrome}>
            {" "}
            {statements === 1 ? NODE_TYPE_NAMES.requirement : CONTENTS_MARK_WORDS.statements}
          </span>
        </span>
        {states.map((state) => (
          <span
            className="inline-flex items-center gap-[5px]"
            data-spec-state-count={state.token}
            key={state.token}
          >
            {state.glyph === undefined ? null : (
              // The word beside it names the shape.
              <span aria-hidden="true" className="inline-flex">
                <NodeGlyph
                  className={`size-3 shrink-0 ${state.glyph.tone}`}
                  token={state.glyph.token}
                />
              </span>
            )}
            {state.count === undefined ? null : (
              <>
                <span {...authorText}>{state.count}</span>{" "}
              </>
            )}
            <span {...pageChrome}>{state.word}</span>
          </span>
        ))}
      </p>
      {noDecision ? (
        <p data-spec-no-decision="" {...pageChrome}>
          {EMPTY_STATE_LINES.spec_no_decision}
        </p>
      ) : null}
      <FilterShownLine shown={shown} />
    </div>
  );
}

/** Who made something, by a name and a shape, as every other row of the page draws an author
 *  (R9): never an identifier, and an agent by its role's word, as a row names one
 *  (`NodeRow.tsx`). Where the model holds no author it draws nothing: a decision's line says so
 *  in its place (`UnknownAuthor`). */
function Author({ actor }: { actor: Actor | undefined }): ReactNode {
  const agentText = useAgentText();
  const kind = authorKind(actor);
  if (kind === "unknown") return null;
  const name = agentText.author(actor);
  return (
    <span className="inline-flex items-center gap-1" data-spec-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
      <span {...authorText}>{kind === "agent" ? agentRoleWord(name) : name}</span>
    </span>
  );
}

/** What a decision's line says where the model holds no author for its decision (R5), in the
 *  page's own words and with the shape of an author nobody recorded, as a row's opened body says
 *  it (`NodeRow.tsx`). */
function UnknownAuthor(): ReactNode {
  return (
    <span className="inline-flex items-center gap-1" data-spec-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.unknown} />
      <span {...pageChrome}>{CONTROL_LABELS.unknown_author}</span>
    </span>
  );
}

/** When something was made, by its day. */
function Day({ at }: { at: string }): ReactNode {
  return (
    <span className="whitespace-nowrap" {...authorText}>
      {shortDay(at)}
    </span>
  );
}

/** A decision's words quoted from a person or an agent, between the page's own curly quotes. A
 *  decision with no words is named by its kind's word, so no quote is empty. */
function Quote({ decision }: { decision: SpecDecision }): ReactNode {
  if (decision.quote === "") return <span {...pageChrome}>{NODE_TYPE_NAMES[decision.type]}</span>;
  const words = decision.quote;
  return (
    <>
      <span {...pageChrome}>“</span>
      <span {...authorText}>
        {/* spec-decision-line: the quote as one line of words `specDecidedBy` named. */}
        {words}
      </span>
      <span {...pageChrome}>”</span>
    </>
  );
}

/** Where the link to a decision goes: its node's own address, where the model holds one and it
 *  opens a page. A person's opens none (`PagedReferenceRoute`), and is drawn as words. */
function routeOf(decision: SpecDecision | undefined): PagedReferenceRoute | undefined {
  const route =
    decision?.reference === undefined ? undefined : parseNodeReference(decision.reference);
  return route?.kind === "person" ? undefined : route;
}

/** One part of a line `dotted` draws. */
interface LinePart {
  /** Whether it draws anything: false for an `Author` of nobody, which draws nothing. */
  readonly drawn?: boolean;
  readonly key: string;
  /** What it draws; `null` where the model holds nothing for it. */
  readonly part: ReactNode;
}

/** The parts of one line with a middle dot before each drawn part that follows another, so a
 *  part that draws nothing leaves no dot behind. */
function dotted(parts: readonly LinePart[]): ReactNode {
  const drawn = parts.map(({ drawn: shown, part }) => shown ?? part !== null);
  return parts.map(({ key, part }, place) => (
    <Fragment key={key}>
      {drawn[place] === true && drawn.slice(0, place).includes(true) ? (
        <span {...pageChrome}> · </span>
      ) : null}
      {part}
    </Fragment>
  ));
}

/** The statements under one parent: that parent's own line as the group's heading, then each
 *  statement, with the decision the model heads it with (`SpecRun.decision`), the first of the
 *  group drawn with no line above it. A group after another stands under a line of its own, so
 *  one line parts every two statements. The statements of every run are one list, each keyed by
 *  its node (`drawStatement`), so a statement that another run comes to hold - a run written
 *  before its own - is not drawn again. */
function Group({
  drawStatement,
  group,
}: {
  drawStatement: (
    statement: SpecStatement,
    head: SpecDecision | undefined,
    first: boolean
  ) => ReactNode;
  group: SpecGroup;
}): ReactNode {
  return (
    <section
      className={`min-w-0 border-t first:border-t-0 ${pageLineBorder}`}
      data-parent-id={group.parent?.id}
      data-spec-group=""
      role="presentation"
    >
      {group.parent === undefined ? null : <GroupHeading parent={group.parent} />}
      {group.runs.flatMap((run, at) =>
        run.statements.map((statement, place) =>
          drawStatement(statement, run.decision, at === 0 && place === 0)
        )
      )}
    </section>
  );
}

/** The node a group of statements hangs under, which the filter draws as no row (R2): its kind,
 *  who made it and when, and its first line. Drawn again only where its parent changes, so a
 *  chunk of statements (`useRowChunks`) does not draw the heading of a group drawn before it
 *  again. */
const GroupHeading = memo(function GroupHeading({ parent }: { parent: SpecParent }): ReactNode {
  return (
    <div
      className="flex min-w-0 flex-col px-1.5 pt-3"
      data-spec-group-heading=""
      role="presentation"
    >
      <p className={`min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}>
        {dotted([
          { key: "kind", part: <span {...pageChrome}>{NODE_TYPE_NAMES[parent.type]}</span> },
          { drawn: parent.by !== undefined, key: "author", part: <Author actor={parent.by} /> },
          { key: "day", part: parent.at === undefined ? null : <Day at={parent.at} /> },
        ])}
      </p>
      <p
        className={`min-w-0 text-[15px] leading-6 font-semibold break-words ${pageInkText}`}
        // A parent with no words is named by its kind's word, which is the page's own, never by
        // its id; any words the parent's author wrote are theirs, whatever they say.
        {...(parent.line === "" ? pageChrome : authorText)}
      >
        {parent.line === "" ? NODE_TYPE_NAMES[parent.type] : parent.line}
      </p>
    </div>
  );
});

/**
 * One decision that shaped a statement, as one line under the statement's words (R5, design part
 * 5.2), which holds every part the model gives it, a middle dot between two: who decided; the
 * question the words answer, by its first sentence whole, also where the group's heading is that
 * question, whose heading draws only its first line; a person's answer's first sentence word for
 * word between quotes, or "chose" and the options where they wrote none; an agent's decision by
 * its heading between quotes and its text's first sentence (`SpecDecision.sentence`), which is its
 * reason's, since today's decisions read holds no agent's reason apart from its words; "Unsure"
 * where the model marks the decision so; its state, with who kept it; its author, or "Author
 * unknown" where the model holds none; its day; "Changed since" where the statement's words
 * changed after the tie that names it; and the link to the whole of it in Decisions (`WholeOf`).
 *
 * The line is an item the focus rests on, inside its statement's row, from `w` or a press: the
 * focus on the line itself draws under it a person's whole answer character for character
 * (`SpecDecision.whole`), or an agent's whole words as a row draws a node's (`RowText`), so a
 * decision is whole in Decisions and one press away here (R2f). A focus on its link draws nothing
 * more: words growing around the link would move it from where the reader found it. The open line
 * is placed on screen by the page's rule (`useRowOnScreen`); it never holds the view's opening
 * focus, which goes to a row that is a tab stop. Every link it holds is out of the tab
 * order, as every control inside a row is (R9).
 */
function DecisionLine({
  changed,
  decision,
  keptBy,
  onFocus,
  open,
  statement,
}: {
  /** Whether the statement changed after the tie that names this decision. */
  changed: boolean;
  decision: SpecDecision;
  /** Who kept the decision, where it stands kept. */
  keptBy: Actor | undefined;
  /** Takes a focus anywhere in the line's box, and whether it is on the line itself. */
  onFocus: (box: HTMLElement, itself: boolean) => void;
  /** Whether the line itself has the focus, which draws the whole of the decision under it. */
  open: boolean;
  /** The statement the line stands under, which Back from the decision returns to. */
  statement: TreeNode;
}): ReactNode {
  const box = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(box, open);
  const agentText = useAgentText();
  // Where the person wrote no answer the quote is the options they chose, which "chose" says, so
  // the line says them once.
  const chosen = decision.chose.join(", ");
  const quoted = decision.chose.length === 0 || decision.quote !== chosen;
  return (
    <div
      aria-level={2}
      className={`-mx-1.5 min-w-0 rounded-md px-1.5 py-0.5 outline-none ${open ? pageFocusedRow : ""}`}
      data-decision-line={decisionId(decision)}
      data-said={decision.said}
      data-spec-decision=""
      // An item of the outline under its statement's: where the focus goes from a statement
      // (R5's `w`). What only the focus draws is drawn only while the line itself has the focus,
      // never a control inside it.
      onFocus={(event) => onFocus(event.currentTarget, event.target === event.currentTarget)}
      onPointerDown={press}
      ref={box}
      role="treeitem"
      tabIndex={-1}
    >
      <p
        className={`min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}
        data-spec-line=""
      >
        {dotted([
          {
            key: "said",
            part: (
              <span
                className={`font-semibold ${pageDecisionText}`}
                data-spec-said=""
                {...pageChrome}
              >
                {SAID_WORDS[decision.said]}
              </span>
            ),
          },
          {
            key: "question",
            part:
              decision.question === undefined ? null : (
                <span data-spec-question="" {...authorText}>
                  {/* spec-decision-line: the question as one line of words `specDecidedBy` named. */}
                  {decision.question}
                </span>
              ),
          },
          {
            key: "quote",
            part: quoted ? (
              <span className={pageInkText} data-spec-quote="">
                <Quote decision={decision} />
              </span>
            ) : null,
          },
          {
            key: "sentence",
            part:
              decision.sentence === undefined ? null : (
                <span data-spec-sentence="" {...authorText}>
                  {/* spec-decision-line: the agent's first sentence `specDecidedBy` named. */}
                  {decision.sentence}
                </span>
              ),
          },
          {
            key: "chose",
            part:
              decision.chose.length === 0 ? null : (
                <>
                  <span {...pageChrome}>{SPEC_WORDS.chose} </span>
                  <span {...authorText}>{chosen}</span>
                </>
              ),
          },
          {
            key: "unsure",
            part: decision.unsure ? (
              <span data-node-unsure="" {...pageChrome}>
                {CONTROL_LABELS.unsure}
              </span>
            ) : null,
          },
          {
            key: "state",
            part:
              decision.state === undefined ? null : (
                // The state's word is the page's own, a line of words apart from who kept it,
                // which is the record's: as the decision cell drew them (d.1 #15 to #28).
                <span data-node-state={decision.state}>
                  <span {...pageChrome}>{nodeStateWord(decision.state)}</span>
                  {/* "Kept by" names the person who kept it, by the page's one name for them. */}
                  {decision.state === "kept" && keptBy !== undefined ? (
                    <>
                      {" "}
                      <span data-kept-by="" {...authorText}>
                        {agentText.author(keptBy)}
                      </span>
                    </>
                  ) : null}
                </span>
              ),
          },
          {
            key: "author",
            part:
              authorKind(decision.by) === "unknown" ? (
                <UnknownAuthor />
              ) : (
                <Author actor={decision.by} />
              ),
          },
          { key: "day", part: decision.at === undefined ? null : <Day at={decision.at} /> },
          {
            key: "changed",
            part: changed ? (
              <span data-spec-changed-since="" {...pageChrome}>
                {SPEC_WORDS.changed_since}
              </span>
            ) : null,
          },
          {
            drawn: decisionsPath(decision) !== undefined,
            key: "whole",
            part: <WholeOf decision={decision} statement={statement} />,
          },
        ])}
      </p>
      {open ? <WholeWords decision={decision} /> : null}
    </div>
  );
}

/** What the focus on a decision's line draws under it (R5): an agent's words whole, as a row
 *  draws a node's (`RowText`), each reference by its name, with no limit of lines, or a person's
 *  whole answer as the store holds it, character for character, where it holds more than the
 *  quote; nothing where the quote is the whole of it. */
function WholeWords({ decision }: { decision: SpecDecision }): ReactNode {
  if (decision.words !== undefined) {
    return (
      // The words' box the page styles a node's drawn words by (`styles.css`).
      <div
        className={`mt-1 min-w-0 text-sm leading-[21px] [overflow-wrap:anywhere] ${pageInkText}`}
        data-node-words=""
        data-spec-whole-words=""
      >
        <RowText
          markdown={decision.words.markdown}
          source={decision.words.source}
          tree={decision.words.tree}
        />
      </div>
    );
  }
  if (decision.whole === undefined) return null;
  return (
    <p
      className={`mt-1 min-w-0 text-sm leading-[21px] whitespace-pre-wrap [overflow-wrap:anywhere] ${pageInkText}`}
      data-spec-whole-answer=""
      {...authorText}
    >
      {decision.whole}
    </p>
  );
}

/** The address of `decision`'s entry under Decisions, in a form the page already reads for a node
 *  under a view: an ask's by `?ask=` beside the view's own address (`issue-address.ts`), and a
 *  block's by its fragment (`blockPath`: `presetPath` with `blockFragment`); undefined where its
 *  reference names neither. */
function decisionsPath(decision: SpecDecision): string | undefined {
  const route = routeOf(decision);
  if (route === undefined || !("key" in route)) return undefined;
  if (route.kind === "ask") {
    return `${presetPath(route.key, "decisions")}?${new URLSearchParams({ ask: route.id })}`;
  }
  return blockPath({ reference: decision.reference }, "decisions");
}

/**
 * The link to the whole of a decision, "whole answer ›" or "whole decision ›" (design part 5.2,
 * root R6: "to the decision, which Decisions draws whole"): its press puts the view control on
 * Decisions with the focus on that decision's entry, in view (`decisionsPath`), and writes one
 * entry of the reader's history. Before it, the entry the reader leaves is given the address of
 * the statement the line stands under (`blockPath`), so Back returns to Spec at that statement
 * (the architect's ruling 5). It is out of the tab order as every control inside a row is (R9).
 */
function WholeOf({
  decision,
  statement,
}: {
  decision: SpecDecision;
  statement: TreeNode;
}): ReactNode {
  const { search } = useLocation();
  const to = decisionsPath(decision);
  if (to === undefined) return null;
  // The statement's place in Spec, with the reader's words and state kept.
  const statementAt = blockPath(statement, "spec");
  const back =
    statementAt === undefined ? undefined : createPath({ ...parsePath(statementAt), search });
  return (
    <Link
      // One unit: "whole decision ›" broke between its words at 768 px, "whole" ending one line
      // and "decision ›" starting the next.
      className={`${pageInlineLink} font-semibold whitespace-nowrap ${pageInkText}`}
      data-spec-whole=""
      {...(back === undefined ? {} : { returnTo: back })}
      tabIndex={-1}
      to={to}
      {...pageChrome}
    >
      {decision.type === "ask" ? SPEC_WORDS.whole_answer : SPEC_WORDS.whole_decision}{" "}
      <span aria-hidden="true">›</span>
    </Link>
  );
}

interface SpecRowProps {
  editable: boolean;
  editing: string | undefined;
  focused: boolean;
  /** Takes a focus anywhere in the row, once a press that gave it is over: the row's element and
   *  its node. The body's own callback, the same from render to render. */
  onFocus: (row: HTMLElement, node: TreeNode) => void;
  /** What a key pressed on this row reported when it had nowhere to go. */
  report?: string;
  rowKey: string | undefined;
  tabStop: boolean;
}

/**
 * One statement, a row at the column's whole width, 24 px from the next with a line between
 * (design part 5.2). Its first line starts with its number in bold (`spec-index.ts`'s
 * `statementNumbers`), and at its right end stand its state, as a word with its shape, once the
 * reads it comes from are held, and its checks' link (`CheckCount`), where a check serves it;
 * both float, so its words wrap under them at the row's whole width and no column stays empty
 * beside them. Its words are whole, with no limit of lines, with the focus or without it (R6):
 * the view is where a statement is read, so it draws every word of it, as its author wrote it.
 * Its chips stand on the words' own line after their last word, as a row of the outline draws
 * its trail (`NodeRow.tsx`), and "No decision" ends that line where other statements have a
 * decision and this one has none (R35). While editing, the same document stage replaces the
 * words and the chips move below it. Under its words stands one line for each decision that
 * shaped it (`DecisionLine`), in the model's order: the one its run is headed by, then each
 * other.
 *
 * It is drawn again only where one of its props changes (`memo`): a chunk of statements drawn
 * after the first (`useRowChunks`) would draw every statement before it again as well. Its
 * callbacks are the body's own, the same from render to render, and each is called with its own
 * node.
 */
const Statement = memo(function Statement({
  checks,
  context,
  editable,
  editing,
  first,
  focused,
  head,
  keptByOf,
  marked,
  noDecision,
  number,
  onFocus,
  onLineFocus,
  openLine,
  report,
  rowKey,
  statement,
  tabStop,
  wordsPress,
}: SpecRowProps & {
  /** What its checks' link counts; undefined for a statement the whole tree does not hold. */
  checks: StatementChecks | undefined;
  context: boolean;
  /** Whether it is the first of its group, which no line parts from what stands above it. */
  first: boolean;
  /** The decision its run is headed by (`SpecRun.decision`). */
  head: SpecDecision | undefined;
  /** Who kept a decision, where it stands kept. */
  keptByOf: (decision: SpecDecision) => Actor | undefined;
  /** Whether the reads its mark comes from hold an answer. */
  marked: boolean;
  /** Whether it says "No decision" at the end of its words. */
  noDecision: boolean;
  /** Its number; undefined for a statement the whole tree does not hold. */
  number: number | undefined;
  /** Takes a focus inside one of its decisions' lines, once a press that gave it is over: the
   *  line's box, its decision, and the line's key where the line itself has the focus. */
  onLineFocus: (box: HTMLElement, decision: SpecDecision, open: string | undefined) => void;
  /** The key of the decision's line that has the focus itself (`SpecFilterBody`'s `openLine`). */
  openLine: string | undefined;
  statement: SpecStatement;
  /** Whether a press on the statement's words gives it focus without placing it. */
  wordsPress: boolean;
}): ReactNode {
  const node = statement.node;
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  const press = useViewRowOnScreen(row, focused, editing === undefined && !wordsPress);
  useOutOfTabOrder(words, editing === undefined);
  // The link to the checks that serve it, drawn only where one does, and where its reference
  // names the block the Verification view puts the focus on.
  const toChecks =
    checks !== undefined && checks.all > 0 ? blockPath(node, "verification") : undefined;
  // Every gap and chip on the statement but the gap its state already says: "No check" is the
  // state at the right of its first line, and a chip beside it would say it twice. The rest are
  // drawn as the outline draws them (R4, R10).
  const edged = { ...node, gaps: node.gaps.filter((gap) => gap !== "no_check") };
  const edges = edged.alsoUnder.length > 0 || edged.chips.length > 0 || edged.gaps.length > 0;
  // The chips at the end of the words, on their line, as a row of the outline draws its trail
  // (`NodeRow.tsx`), and "No decision" after them, in the trail's 12 px.
  const trail =
    edges || noDecision ? (
      <span
        className={`ml-1.5 inline-flex max-w-full flex-wrap items-baseline gap-x-2 align-baseline text-xs leading-6 ${pageQuietText}`}
        data-node-trail=""
      >
        {edges ? <NodeEdges node={edged} /> : null}
        {noDecision ? (
          <span data-spec-no-decision="" {...pageChrome}>
            {SPEC_WORDS.no_decision}
          </span>
        ) : null}
      </span>
    ) : null;
  const decisions = head === undefined ? statement.alsoShapedBy : [head, ...statement.alsoShapedBy];
  return (
    <div
      aria-level={1}
      className={`flow-root min-w-0 px-1.5 py-3 outline-none ${first ? "" : `border-t ${pageLineBorder}`} ${
        focused ? pageFocusedRow : ""
      }`}
      data-editable={editable ? "" : undefined}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      // The attributes every row of the outline carries, so the page's own readers find a
      // statement of this body as they find a row of the tree (`e2e/issue-page.ts`'s
      // `drawnRows` and `nodeRow`), and the outline's keys walk it (`useTreeKeymap.ts`).
      data-node-row=""
      data-node-type={node.type}
      data-row-key={rowKey}
      data-spec-mark={marked ? statement.mark : undefined}
      data-spec-statement=""
      // Any focus inside the row but on a decision's line is the reader on this statement - a
      // chip or a link of its words as much as the row itself - as a row of the outline takes it
      // (`NodeRow.tsx`), and only once a press that gave it is over (`usePressFocus`); a line
      // takes its own (`DecisionLine`).
      onFocus={(event) => {
        if (event.target instanceof Element && event.target.closest(DECISION_BOX) !== null) {
          return;
        }
        onFocus(event.currentTarget, node);
      }}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      {/* Each part of the first line stands a space from the next in the row's text - the number,
          the state's word, the checks' link and the words - so a screen reader, find in page and
          a copy read them as words apart; the floats and the flex box lay out no such space. */}
      {number === undefined ? null : (
        <>
          <span
            className={`float-left mr-2 text-[15px] leading-6 font-semibold ${context ? pageQuietText : pageInkText}`}
            data-spec-number=""
            {...authorText}
          >
            {number}
          </span>{" "}
        </>
      )}
      {marked || toChecks !== undefined ? (
        <>
          <span
            className="float-right ml-3 flex max-w-full flex-wrap items-center justify-end gap-x-3 text-xs leading-6"
            data-spec-standing=""
          >
            {marked ? (
              <span
                className={`inline-flex items-center gap-1 font-medium whitespace-nowrap ${MARK_TONES[statement.mark]}`}
                data-spec-state={statement.mark}
              >
                {/* The word beside it names the shape. */}
                <span aria-hidden="true" className="inline-flex">
                  <NodeGlyph className="size-3.5 shrink-0" token={markToken(statement.mark)} />
                </span>
                <span {...pageChrome}>{sentenceCase(markWord(statement.mark))}</span>
              </span>
            ) : null}{" "}
            {toChecks === undefined || checks === undefined ? null : (
              // The link stands in a box of its own, as tall as its line: a flex item itself, the
              // link would be a box that its 6 px of `dispatch-inline-link` padding above and
              // below grows to 36 px under 1280 px, and the float would push the words' second
              // line aside too (design part 5.2: the words wrap under it at the whole width).
              <span className="min-w-0">
                <CheckCount checks={checks} counted={marked} to={toChecks} />
              </span>
            )}
          </span>{" "}
        </>
      ) : null}
      <div
        className={`text-[15px] leading-6 ${context ? pageQuietText : pageWordsText}`}
        data-node-words=""
        ref={words}
      >
        {editing !== undefined ? (
          // The stage is a flex box, which sets its own formatting context, so the browser lays
          // it out beside the number and the state, floats, and not under them as it does the
          // words: a column 10 px wide at 390 px, one letter to a line. It clears them, so it
          // takes the row's whole width under them, as the words do from their second line on
          // (design part 5.2).
          <div className="clear-both flex min-w-0 flex-col" ref={stage} {...authorText} />
        ) : (
          <>
            <RowText markdown={node.text} source={node.source} tree={node.tree} />
            {/* A direct child, so the styles draw the trail after the last word. */}
            {trail}
          </>
        )}
      </div>
      {editing !== undefined && trail !== null ? (
        <div className="flex min-w-0 flex-wrap items-baseline">{trail}</div>
      ) : null}
      {decisions.length === 0 ? null : (
        // biome-ignore lint/a11y/useSemanticElements: a treeitem owns its child rows through a group, and a fieldset groups form fields.
        <div className="clear-both mt-1 flex min-w-0 flex-col" role="group">
          {decisions.map((decision, place) => {
            const key = `${node.id} ${decisionId(decision)}`;
            return (
              <DecisionLine
                // Only the decision its run is headed by has the tie the model reads it from.
                changed={place === 0 && statement.changedSince}
                decision={decision}
                keptBy={keptByOf(decision)}
                key={key}
                onFocus={(box, itself) => onLineFocus(box, decision, itself ? key : undefined)}
                open={openLine === key}
                statement={node}
              />
            );
          })}
        </div>
      )}
      <RowReport line={report} />
    </div>
  );
});

/**
 * The link to the checks that serve a statement, at the right end of its first line after its
 * state (design part 5.2): how many there are, how many of them its child issues hold, and how
 * many of the issue's own failed (`spec-checks.ts`'s `checksWords`), each count the author's
 * number and the rest the page's words. It is a link to the Verification view with the focus on
 * the statement's row (`blockPath`), out of the tab order as every control inside a row
 * is (R9), so the tree's `f` reaches it. Its words wrap at a space, so it makes no row scroll
 * sideways at 320 px.
 */
function CheckCount({
  checks,
  counted,
  to,
}: {
  checks: StatementChecks;
  /** Whether the reads the issue's own checks and their states come from are held. */
  counted: boolean;
  to: string;
}): ReactNode {
  return (
    <Link
      className={`${pageInlineLink} ${pageQuietText}`}
      data-spec-checks={checks.all}
      tabIndex={-1}
      to={to}
    >
      {checksWords(checks, counted).map((part) => (
        <span key={part.key} {...(part.count ? authorText : pageChrome)}>
          {part.words}
        </span>
      ))}
    </Link>
  );
}

/** A row the filter kept that is no statement: a node an address named, which outranks the
 *  filter (R20). It is drawn by its kind and its words at the column's whole width, under a line
 *  as a statement is, with no state and no decision. Its words are whole, with the focus or
 *  without it, and their links stay out of the tab order. A key with nowhere to go says so under
 *  its words, as on a statement. */
const OtherRow = memo(function OtherRow({
  editable,
  editing,
  focused,
  node,
  onFocus,
  report,
  rowKey,
  tabStop,
}: SpecRowProps & { node: TreeNode }): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  const press = useViewRowOnScreen(row, focused, editing === undefined);
  useOutOfTabOrder(words, editing === undefined);
  return (
    <div
      aria-level={1}
      className={`min-w-0 border-t px-1.5 py-3 outline-none first:border-t-0 ${pageLineBorder} ${
        focused ? pageFocusedRow : ""
      }`}
      data-editable={editable ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-row-key={rowKey}
      data-spec-other=""
      // Any focus inside the row is the reader on it, as on a statement.
      onFocus={(event) => onFocus(event.currentTarget, node)}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <p className={`text-xs leading-5 ${pageQuietText}`} {...pageChrome}>
        {NODE_TYPE_NAMES[node.type]}
      </p>
      {editing !== undefined ? (
        <div className="flex min-w-0 flex-col" ref={stage} {...authorText} />
      ) : (
        <div className={`text-[15px] leading-6 ${pageWordsText}`} data-node-words="" ref={words}>
          <RowText markdown={node.text} source={node.source} tree={node.tree} />
        </div>
      )}
      <RowReport line={report} />
    </div>
  );
});

/** What a key pressed on a row reported when it had nowhere to go, under the row's words, in the
 *  words the outline says it in (the tester's F16, `NodeRow`'s `report`); nothing where it
 *  reported nothing. */
function RowReport({ line }: { line: string | undefined }): ReactNode {
  if (line === undefined) return null;
  return (
    <p
      className={`text-xs leading-5 ${pageMutedText}`}
      data-row-report=""
      role="status"
      {...pageChrome}
    >
      {line}
    </p>
  );
}
