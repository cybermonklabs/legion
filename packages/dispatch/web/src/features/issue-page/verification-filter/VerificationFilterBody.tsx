import {
  createContext,
  Fragment,
  type KeyboardEvent,
  type MouseEvent,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useLocation } from "react-router-dom";

import type { Actor, CheckBlock } from "../../../api/types";
import { ShowMore } from "../../../components/ShowMore";
import { shortCommit } from "../../../lib/commits";
import {
  pageColumn,
  pageControlHeight,
  pageControlHitArea,
  pageFailedText,
  pageKindBullet,
  pageKindTag,
  pageLinkTarget,
  pageWordsText,
} from "../../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { blockFragment } from "../../refs/block-reference";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { parseNodeReference } from "../../refs/routes";
import { appKeymap } from "../../shell/keymap";
import { agentRoleWord } from "../agent-role";
import { type HeadingGroups, type HeadingWords, useOfferHeadings } from "../heading-groups";
import { IssueLink as Link } from "../IssueLink";
import { bringOnScreen, LINE_SPACE } from "../identity-block";
import { blockPath } from "../issue-address";
import { lineWordsRaw, type NodeChip, type TreeNode } from "../issue-tree";
import { NodeFacts } from "../NodeFacts";
import { NodeGlyph } from "../NodeGlyph";
import { NODE_EDITED_MARKS } from "../NodeRow";
import { DeletedLine, NodeParentLine } from "../node-line";
import { shortDay } from "../node-time";
import {
  headingLineCut,
  type LineNames,
  type OneLineBox,
  statedLine,
  useIssueNames,
  useOneLineBox,
} from "../one-line";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import {
  authorKind,
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  SPEC_WORDS,
  STATE_LINES,
  VERIFICATION_WORDS,
} from "../page-words";
import { RowText } from "../RowText";
import { useStandingRow } from "../readers-row-landing";
import { type ReaderRow, type RowDrawing, useOfferDrawings } from "../readers-row-record";
import { ROWS_PENDING_ATTRIBUTE, rowsForLanding } from "../row-chunks";
import { NamedFailedReadLines } from "../slots/failed-read-line";
import {
  useAddressActed,
  useAddressLanding,
  useGroupLanding,
} from "../spec-filter/address-landing";
import { statementNumbers } from "../spec-filter/spec-index";
import { COUNT_SEPARATOR, CountsRun } from "../stated-parts";
import { useRowChunks } from "../useRowChunks";
import { moveToRow } from "../useTreeKeymap";
import {
  type FilterShown,
  FilterShownLine,
  stateIn,
  useFilterShown,
  useOfferFilter,
  useStateOn,
  type ViewFilter,
} from "../view-row-tools";
import { NO_STATEMENT_GROUP } from "./no-statement-group";
import {
  type CheckReading,
  type StatementReading,
  type VerificationReading,
  verificationReading,
} from "./statement-state";
import { type DrawnGroup, drawnGroups, GROUP_PAGE } from "./verification-groups";
import { childChecks, type VerificationIndexLine, verificationIndex } from "./verification-index";
import {
  checkTone,
  type DrawnStatement,
  drawnReading,
  eachCheckOnce,
  VERIFICATION_STATES,
  verificationFilter,
} from "./verification-states";

/** The three reads in the one order the body says the failed ones in, whatever order it is given
 *  them in: the coverage read, then the results read, then the Verification document's blocks
 *  read. */
const VERIFICATION_READS = ["coverage", "results", "blocks"] as const;

/** The three reads the Verification view is drawn from: the coverage read, the results read and
 *  the blocks read of the Verification document its checks live in, which places each check
 *  under the statements it serves. */
export type VerificationRead = (typeof VERIFICATION_READS)[number];

/** How the reads the body is drawn from stand: one still out, all of them answered, or one or
 *  more failed before they first answered, each by its name (`FailedRead`). The body says the
 *  failed ones in an order of its own (`VERIFICATION_READS`), whatever order they are given in. */
export type VerificationReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly failed: Partial<Record<VerificationRead, FailedRead>>;
    };

/** A read that failed before it first answered, as its line takes it (`FailedReadLine`): which
 *  refusal the line says, the read's `errorUpdateCount`, which keys the line's alert so it is
 *  announced once for each refusal and not again when a run pauses (`FailedReadLine`'s
 *  `failure`); the press that asks that read alone again; and whether it runs again, while which
 *  a press asks nothing more. */
export interface FailedRead {
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
}

/** Whether a words query is typed: not empty once trimmed, which is how `presetView` reads a
 *  query, so a query of spaces alone is no query. The body is given the view with no query
 *  (`whole`) only where this holds, and the slot and the body's tests build it by this one rule. */
export function queryTyped(query: string): boolean {
  return query.trim() !== "";
}

/**
 * The Verification filter's body (dispatch://INFRA-6968's design part 5.3): how each statement is
 * proved, and what happened, in one column at the column's whole width.
 *
 * It draws, in this order, the view's header, which counts what the view holds in words with
 * their units (the issue's own checks, the statements covered, the one commit the results are
 * read at, and how many checks and statements stand in each state, by word and shape); then one
 * group for each statement, in the spec's order, under a one-line heading - the statement's number
 * and first line as a link to the statement in Spec, and its checks' counts by state and in child
 * issues - with the statement's gaps in full under it, its checks, the control for the checks its
 * pages do not draw yet and the count of its child issues' checks; then the checks that serve no
 * statement, "Serve no statement", as the last group; then each other row an address named. The
 * statement's own text, state and parent are Spec's, and stand nowhere here (design part 5.4).
 * Each group's heading stands at its group's top, and once it has scrolled under the view row the
 * heading line under that row names the group in its place (`heading-line.tsx`, which the body
 * hands its groups, `useOfferHeadings`). A group draws 50 checks, and its control draws the next
 * 50 (root R40).
 *
 * A check stands whole in one place: under the first statement of the ones it serves whose group
 * draws it (`verification-groups.ts`), and under each other one as one line that names it and
 * where it stands whole. Whole, it draws its words, its state and its latest result's day at its
 * first line's right end, one 12 px line of its issue's key where it is a child's, its surface,
 * its `when`, the other statements it serves and its gaps, its latest result whole, its line of
 * earlier results, and its facts one press away.
 *
 * All of it is one tree, named as the outline is. Its first row is the issue's own, which holds
 * the header, so the page's `t k`, which focuses the tree's tab stop, leaves the view's top on
 * screen; a focused tree element would leave the top of a view taller than the screen above it.
 * Then come each statement's group, with its checks in one group of rows under it, each check that
 * serves no statement, and each other row. One row holds the tree's tab stop (WAI-ARIA's roving
 * tabindex): the issue's, until the stop moves, and again when the row that held it is no longer
 * drawn. The tree answers the outline's keys (`j`, `k`, the arrows, Home, End, Enter, `o`) by a
 * handler of its own, and the page's `?` lists none of them: a binding of the page's keymap is a
 * row of that list.
 *
 * What it says of a statement and of a check is `statement-state.ts`, which is pure. What it
 * says of the issue - the header, the states' counts, how each statement stands and so the state a
 * statement is narrowed by - is read from the view with no words query. The view the query left
 * says which statements and checks are drawn, and each check drawn is read from the view with no
 * query too: its state, its latest result and its count of earlier results, with the earlier
 * results the query kept drawn under its latest. So a query narrows the rows and never changes
 * how a statement or a check reads, what the header counts, or how much of a check it draws for
 * matching more of it. A query that matches nothing keeps the issue's row, and the body says so
 * under its header. Three rules of the page are drawn here:
 *
 * - **One commit, drawn once.** The header names the commit the issue's results are read
 *   against; no check or result draws a commit of its own, on its line or in its opened facts,
 *   and a result recorded against another commit says so in its check's word, "Out of date".
 * - **Seven states, each a word and a shape.** A check's state is the page's own
 *   (`NODE_STATE_WORDS.check`), drawn with the shape its token carries (`NodeGlyph`), so no
 *   state is told from another by colour alone.
 * - **Covered, never proven.** The header counts the statements that carry a check, the child
 *   issues' checks included, as covered; no count or heading of this body reads proven or met
 *   for it, because a statement that has a check is not a statement that is true.
 *
 * A check's four attributes and what its result recorded are its node's facts
 * (`check-node-facts.ts`), drawn in the body that opens while the reader's focus is anywhere in the
 * check's row and while the reader has pressed it open, as the outline opens a focused node's
 * body: a `run` as a command with its own copy control, which breaks only where a shell lets a
 * word break, a screenshot as a picture, `when` as words; in a column under 480 px each fact
 * stands on a line of its own.
 *
 * An address that names a row the tree draws puts the focus on that row, once per following of
 * the address and once every read the page's tree is built from has settled, as the Spec view's
 * address does (`SpecFilterBody`), and that row takes the tab stop as the focus does, from where
 * the reader may move it on. A reader who acted since they followed the address keeps the focus
 * where they put it, and the tab stop where it was.
 *
 * A view of many checks draws the groups whose first row is among the rows that fill two screens,
 * as the tree lays them out, in its first drawing, each whole - its checks and its control for
 * the rest - and the other groups below them in chunks, each in a task of its own
 * (`useRowChunks`), the tree carrying `data-rows-pending` until every group is drawn: drawn at
 * once, the checks of the largest issues held the main thread for seconds. The row an address
 * names, the group it names by its fixed fragment and the tab stop are drawn in the first
 * drawing, with the groups before them; a key that moves to a row not drawn yet draws through it
 * first, and a group drawn stays drawn whatever a press of another group's control adds above it.
 */
export function VerificationFilterBody(props: VerificationFilterBodyProps): ReactNode {
  // The body draws the groups that fill two screens and the rest in chunks (`useRowChunks`), which
  // counts the rows the body holds when it is first drawn, and it holds none until its three
  // reads have answered. A body first drawn before that would count none, be done at once, and
  // draw the groups that arrive whole, in one task. So the body is drawn anew once they answer,
  // when it has no row to lose, and chunks what it holds then.
  return (
    <VerificationBody key={props.reads.state === "answered" ? "answered" : "waiting"} {...props} />
  );
}

interface VerificationFilterBodyProps {
  /** The reader's acts since they followed the address: a controller their first act aborts,
   *  which the stage starts once for each following (`StageSlot`'s `ReaderActsWatch`) and the
   *  landing reads, as the Spec view's does (`SpecFilterBody`'s `addressActs`). None where the
   *  body is drawn without the stage, which then lands as where the reader made no act. */
  addressActs?: RefObject<AbortController | undefined>;
  /** The node the address names (`named`, its id) and the call told whether the body draws a row
   *  of it with the reader's state applied (`tell`), before the browser paints and again as what
   *  it draws changes, once all three reads have answered (`slots/view-verification.tsx`). */
  addressed?: { readonly named: ReadonlySet<string>; readonly tell: (drawn: boolean) => void };
  /** The issue's checks with the results recorded against them, as the results read answers
   *  them (`GET /api/v1/issues/{key}/results`), which the page has already read for its tree. */
  checks: readonly CheckBlock[];
  /** The ids of the rows the filter draws as context, which under Verification is every
   *  statement (`presets.ts`). */
  context: ReadonlySet<string>;
  /** The group the address names by its fixed fragment (`IssueAddress.group`): the checks that
   *  serve no statement, `#no-statement`. The body lands on it, its top at the view row's foot,
   *  once every read the tree is built from has settled (`readsSettled`), once per following of
   *  the address (`useGroupLanding`). Undefined for an address that names none. */
  group?: string;
  /** The names' line while the page's names reads stand failed (`outline-reads.ts`'s
   *  `useOutlineReads`), the outline's own: its words and a Retry that asks those reads again, and
   *  none while they do not stand failed. Every reference the rows and the headings draw waits on
   *  those names (`published`), so while they stand failed each is drawn as its address; the line
   *  says why. The body draws it over the tree after its own reads' lines, as the outline draws it
   *  after the lines of the reads its rows come from. */
  namesLine: OutlineReads["names"];
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws in the render that draws it
   *  (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a reference
   *  the page is asking for waits on the page's answer from a row's first render, rather than
   *  being read again by the row (R8). */
  published: PublishedReferences;
  /** What the entry of the reader's history records of the row they had there
   *  (`readers-row-record.ts`'s `recordedRowOf`): where the tree draws a row of that node, or one
   *  now standing where it stood (`useStandingRow`), it takes the landing, the focus and the tab
   *  stop before the row or the group the address names (`useAddressLanding`). */
  readerRow?: ReaderRow;
  /** How the three reads the body is drawn from stand (the slot's `reads`): the coverage read,
   *  the results read and the blocks read of the Verification document. Until all three hold an
   *  answer the body draws its tree with no row and no line in it, so it never says that an
   *  issue has no checks, or that a check serves no statement, before the reads that hold them
   *  are in. A read that failed before it first answered holds nothing to draw, so the body says
   *  so over the tree, in one line of the page's words for each such read with a Retry that asks
   *  that read alone again, and keeps its tree with nothing in it, as it does while a read is
   *  out. A read that has answered once stays answered when a later refetch fails: the body
   *  draws what it last answered. */
  reads: VerificationReads;
  /** Whether every read the page's tree is built from has answered, with its data or with its
   *  failure (`useOutlineReads`'s `readsSettled`), which the row the address names waits on
   *  before it takes the focus and the tab stop (`reveal`). False where none is given, so a body
   *  given no address lands nowhere. */
  readsSettled?: boolean;
  /** The id of the node the address names (`useAddressTarget`'s last node of `reveal`). Where
   *  the tree draws a row of its own for that node, the row takes the focus and the tab stop once
   *  per following of the address, unless the reader has acted since they followed it
   *  (`addressActs`); a check it names is drawn, whatever page of its group it stands on. */
  reveal?: string;
  /** The tree as the Verification filter left it (`presetView`). */
  view: TreeNode;
  /** The Verification view with no words query, where a query is typed: what the issue holds,
   *  whatever the query left of it. The header, the states' counts, each statement's state and
   *  its count of child issues' checks, and every check drawn are read from it. A query is typed
   *  where it is not empty once trimmed, as `presetView` reads it, so a query of spaces alone is
   *  none. Where none is typed it is `undefined`: the body reads all of that from `view`, and no
   *  result counts as kept by a query. */
  whole: TreeNode | undefined;
}

function VerificationBody({
  addressActs,
  addressed,
  checks,
  context,
  group,
  namesLine,
  published,
  readerRow,
  reads,
  readsSettled = false,
  reveal,
  view,
  whole,
}: VerificationFilterBodyProps): ReactNode {
  // The query's reading, which says which rows the body draws, and the issue's, which every row
  // drawn is read from and which says how the issue stands. With no query typed `whole` is not
  // given, and the two are one reading. The issue's is read again only where `whole` or the
  // checks change, not at each keystroke of a query.
  const queried = whole !== undefined;
  const read = useMemo(() => verificationReading({ checks, view }), [checks, view]);
  const wholeReading = useMemo(
    () => (whole === undefined ? undefined : verificationReading({ checks, view: whole })),
    [checks, whole]
  );
  const issue = wholeReading ?? read;
  // Which state the reader narrowed the body to, in the view row's Filter menu (design part 5.3):
  // a check's or a statement's, which the address holds (`?state=`); nothing is narrowed until
  // they choose one.
  const on = stateIn(VERIFICATION_STATES, useStateOn());
  // What the body draws, as the Checks index counts it (`verification-states.ts`'s
  // `drawnReading`).
  const drawn = useMemo(() => drawnReading(read, issue, queried, on), [issue, on, queried, read]);
  const { loose, others, statements: shown } = drawn;
  // How many checks each group draws, by its id, once the reader pressed its control: 50 until
  // then (`verification-groups.ts`).
  const [pages, setPages] = useState<ReadonlyMap<string, number>>(NO_PAGES);
  const named = useMemo(() => (reveal === undefined ? NO_NAMED : new Set([reveal])), [reveal]);
  const groups = useMemo(
    () => drawnGroups({ loose, named, pages, statements: shown }),
    [loose, named, pages, shown]
  );
  // The issue's row is drawn where the issue holds a row of any kind, so an issue with no
  // statement and no check draws no row at all, only the page's line that it has no checks,
  // with a query typed or not. It is read from the issue's reading and not the query's: a query
  // that matches nothing keeps the header of the whole issue, and the body says under it that
  // the query left nothing.
  const holds = issue.statements.length > 0 || issue.loose.length > 0 || issue.others.length > 0;
  const matched = read.statements.length > 0 || read.loose.length > 0 || read.others.length > 0;
  // The rows are drawn once all three reads hold an answer, and not while one is out or failed.
  const answered = reads.state === "answered";
  const rows = useMemo(
    () => (answered && holds ? treeRows(view.id, groups, others) : []),
    [answered, groups, holds, others, view.id]
  );
  // The rows of `rows` as drawings, in the same order, whether drawn yet or not, which the record
  // of the reader's row is read from (`useOfferDrawings`): each in the group the view draws it in
  // (`data-group`), where a statement's own row stands in its own, and the issue's row and each
  // other row in none.
  const drawings = useMemo<readonly RowDrawing[]>(
    () =>
      answered && holds
        ? [
            { id: view.id },
            ...groups.flatMap((group) => [
              ...(group.statement === undefined ? [] : [{ group: group.id, id: group.id }]),
              ...group.entries.map(({ check }) => ({ group: group.id, id: check.node.id })),
            ]),
            ...others.map(({ id }) => ({ id })),
          ]
        : [],
    [answered, groups, holds, others, view.id]
  );
  useOfferDrawings(drawings);
  // What the body hands the view row's Filter control (`verification-states.ts`): its states
  // with the issue's counts once all three reads have answered, and the words of what it shows
  // while one is on, which its header and its headings say.
  const filter = useMemo(() => verificationFilter(answered ? issue : undefined), [answered, issue]);
  useOfferFilter(filter);
  const filterWords = useFilterShown(filter, on);
  // Each group's heading (`GroupHead`): each statement drawn, by its number and its first line,
  // with its checks' counts by state as the Checks index counts them (`verification-index.ts`)
  // and its child issues' checks (`childChecks`: none while a check's state is on, so a heading
  // counts its own checks in that state alone), and last the checks that serve none, with their
  // count. The heading line under the view row names the group whose heading has scrolled under
  // it, by the same words (`heading-line.tsx`).
  const numbered = whole ?? view;
  const numbers = useMemo(() => statementNumbers(numbered), [numbered]);
  const heads = useMemo(() => {
    const statements = new Map(shown.map((statement) => [statement.node.id, statement]));
    return new Map(
      verificationIndex(drawn, numbers).map((line): [string, GroupHead] => [
        line.node?.id ?? NO_STATEMENT_GROUP,
        groupHead(
          line,
          line.node === undefined ? 0 : childChecks(statements.get(line.node.id), on)
        ),
      ])
    );
  }, [drawn, numbers, on, shown]);
  const headings = useMemo<HeadingGroups>(
    () => ({
      heads: GROUP_HEADS,
      idOf: (head) => head.dataset.headingLine,
      words: new Map([...heads].map(([id, head]) => [id, headingWords(head)])),
    }),
    [heads]
  );
  useOfferHeadings(headings);
  // Each statement of the issue by its address, with its number and the address of its place in
  // Spec, which a check's line of the other statements it serves links (`AlsoServes`). Every
  // statement a check is drawn under is one of the issue's, whatever a query or a state left of
  // them.
  const served = useMemo<ReadonlyMap<string, ServedStatement>>(
    () =>
      new Map(
        issue.statements.flatMap(({ node }): [string, ServedStatement][] => {
          const number = numbers.get(node.id);
          const to = blockPath(node, "spec");
          return node.reference === undefined || number === undefined || to === undefined
            ? []
            : [[node.reference, { number, to }]];
        })
      ),
    [issue, numbers]
  );
  // The lines the body says over the tree: each read that failed before it first answered, by
  // its name with the press that asks it alone again and whether it runs again, in the body's
  // own order (`VERIFICATION_READS`) whatever order the reads are given in, then the names' line
  // (`namesLine`), as the outline draws it after the lines of the reads its rows come from
  // (`outline-reads.ts`'s `useOutlineReads`).
  const failed = reads.state === "failed" ? reads.failed : undefined;
  const failedLines = [
    ...VERIFICATION_READS.flatMap((read) => {
      const line = failed?.[read];
      return line === undefined
        ? []
        : [
            {
              failure: line.failure,
              key: read,
              message: UNREADABLE_LINES[read],
              retry: line.retry,
              retrying: line.retrying,
            },
          ];
    }),
    ...namesLine,
  ];
  // Whether a row of the address's node is drawn: a statement, a check, or another row.
  useLayoutEffect(() => {
    if (!answered || addressed === undefined) return;
    const readings = [...shown, ...shown.flatMap((statement) => statement.checks), ...loose];
    const nodes = [...readings.map(({ node }) => node), ...others];
    addressed.tell(nodes.some(({ id }) => addressed.named.has(id)));
  }, [addressed, answered, loose, others, shown]);
  // The row that holds the tree's one tab stop, by its id in `rows`: the issue's at first. A
  // row the reader's narrowing took out hands it back to the issue's row, in this render rather
  // than in an effect after it, so the tree is never drawn without its stop.
  // Once every read the page's tree is built from has settled, the row the view lands on - the
  // row the reader had (`had`), else the row the address names - takes the stop, once per
  // following of the address, only while the tree draws that row and only where the reader has
  // not acted since they followed the address, as the Spec view's does (`SpecFilterBody`); a key
  // the reader presses moves it on from there, Home to the issue's row included, as from any row,
  // and a narrowing that takes the row out hands it back to the issue's row as above. With no
  // address naming a row and no row recorded the stop is as it was.
  const [rovingId, setRovingId] = useState(view.id);
  if (rovingId !== view.id && !rows.includes(rovingId)) setRovingId(view.id);
  // The tree's element, which the first drawing measures to see how far down the groups drawn
  // reach (`useRowChunks`) and the landings read their rows from.
  const tree = useRef<HTMLDivElement>(null);
  // The groups drawn now (`useRowChunks`): at a cold open the groups whose first row is among the
  // rows that fill two screens, as the tree lays them out - each group whole, its checks and the
  // control for the rest, so the tree's bottom is where the groups drawn end - and every group up
  // to the rows the page is taking the reader to of its own accord: the row the address names,
  // the tab stop, and the group it names with a first commit's rows below its first row, since
  // its landing brings it to the column's top once (`rowsForLanding`). The rest come in chunks,
  // each in a task of its own, below those. A key that goes to a row not drawn yet draws through
  // it first (`chunks.drawThrough`).
  const rowThrough = (id: string | undefined): number =>
    id === undefined ? 0 : rows.indexOf(id) + 1;
  const landing = group === undefined ? undefined : groups.find((each) => each.id === group);
  const landingFirst = landing === undefined ? undefined : firstRowOf(landing);
  const landingPlace = landingFirst === undefined ? -1 : rows.indexOf(landingFirst);
  // The row the entry of the reader's history records they had there (`readerRow`), where the
  // tree draws a row of it, else the row now standing where it stood (`had`, `useStandingRow`):
  // coming back to the entry, the view lands on it before the row or the group the address names,
  // as the Spec view does (`SpecFilterBody`), with a first commit's rows below it, since its
  // landing may bring it to the column's top (`rowsForLanding`). The view lands on `landsOn`. A
  // check that serves several statements is drawn whole under one and as a line under each other
  // (`DrawnUnder`), every one of them under the check's node id: the first commit draws through
  // its last drawing (`lastRowOf`), and the landing takes the drawing the reader had, in the group
  // the entry records (`useAddressLanding`). So a drawing the entry records in a group stands only
  // where that group still draws its node (`groupRows`, read from `drawings`, which holds the rows
  // of chunks not drawn yet too): where the check no longer serves the later statement the reader
  // had it under, that drawing is gone, and the row now standing at its place lands, not the
  // check's whole row under the earlier statement. A drawing in no group - the issue's row, another
  // row, or the row alone that a build before the place recorded or that a press records on the
  // entry it goes to - stands where a row of its node does (`rowIds`).
  const rowIds = useMemo(() => new Set(rows), [rows]);
  const groupRows = useMemo<ReadonlyMap<string, ReadonlySet<string>>>(() => {
    const drawn = new Map<string, Set<string>>();
    for (const { group, id } of drawings) {
      if (group === undefined) continue;
      const ids = drawn.get(group);
      if (ids === undefined) drawn.set(group, new Set([id]));
      else ids.add(id);
    }
    return drawn;
  }, [drawings]);
  const had = useStandingRow({
    acts: addressActs,
    draws: ({ group, id }) =>
      group === undefined ? rowIds.has(id) : groupRows.get(group)?.has(id) === true,
    record: readerRow,
    settled: readsSettled,
    tree,
  });
  const landsOn = had?.readerRow ?? reveal;
  const chunks = useRowChunks(
    rows.length,
    Math.max(
      rowThrough(reveal),
      rowThrough(rovingId),
      landingPlace === -1 ? 0 : rowsForLanding(landingPlace, window.innerHeight),
      had === undefined
        ? 0
        : rowsForLanding(lastRowOf(rows, groups, had.readerRow), window.innerHeight)
    ),
    tree
  );
  // A group drawn stays drawn: a press of a group's control draws more of its checks, and each
  // group after it stands further down the rows, which would take it past the count.
  const [groupsHeld, setGroupsHeld] = useState(0);
  const groupsDrawn = Math.min(
    Math.max(groupsThrough(groups, chunks.count), groupsHeld),
    groups.length
  );
  if (groupsDrawn > groupsHeld) setGroupsHeld(groupsDrawn);
  const firstOther = rows.length - others.length;
  const othersDrawn =
    chunks.count >= rows.length ? others : others.slice(0, Math.max(0, chunks.count - firstOther));
  // The address's row is the stop from the render that lands on it: the stage gives a focus that
  // rests on nothing to the tab-stop row as that render is drawn (`slots/stage.tsx`), before the
  // landing's frame, and a landing whose row lost the focus to another row by then leaves the
  // focus there (`landOnRow`). So the stop is given in this render, as the line above hands it
  // back, under the key the landing takes (the following and the row, `stopGiven`), and not
  // again in that following. It is given only where the reader has not acted since the
  // following, which this one render reads (`addressActs`): for a reader who acted the landing
  // does nothing, but the stage still gives a focus they left on nothing - a turn of the wheel,
  // or a key pressed on the page, before any row was drawn - to the tab-stop row as the rows
  // come, where the address's row would take it off screen; the issue's row, at the view's top,
  // takes it instead. An act draws nothing, so a stop that read it at every render would move
  // at whatever render came next; it is read in this one alone. A key that moved the stop in
  // this following is an act the body holds in its state too (`keyMovedIn`), the one a body
  // drawn without the stage knows of: the row the reader moved to keeps the stop, as it keeps
  // the focus, as the Spec view keeps the row the reader moved to first (`SpecFilterBody`'s
  // `stop`).
  const { acted, following } = useAddressActed(addressActs);
  const addressRow =
    readsSettled && landsOn !== undefined && rows.includes(landsOn) ? landsOn : undefined;
  const [stopGiven, setStopGiven] = useState<string | undefined>(undefined);
  const [keyMovedIn, setKeyMovedIn] = useState<string | undefined>(undefined);
  if (addressRow !== undefined && stopGiven !== `${following}:${addressRow}`) {
    setStopGiven(`${following}:${addressRow}`);
    if (keyMovedIn !== following && !acted) setRovingId(addressRow);
  }
  const tabIndexFor = (id: string): 0 | -1 => (id === rovingId ? 0 : -1);
  // An address that names a row puts the focus on it once every read the page's tree is built
  // from has settled, as the Spec view's does (`useAddressLanding`), and so does a recorded row
  // the reader had, which gives them their place back. The group the address names is landed on
  // only where no row the reader had is: that row comes before it.
  useAddressLanding({
    acts: addressActs,
    drawn: rows.join(" "),
    id: addressRow,
    readerRow: had,
    tree,
  });
  useGroupLanding({
    acts: addressActs,
    drawn: rows.join(" "),
    id: readsSettled && had === undefined ? group : undefined,
    tree,
  });
  // The body's one reading of its width, which every group's heading cuts its statement's first
  // line to (`GroupHeading`), and the names a heading's first line names its references by.
  const column = useRef<HTMLDivElement>(null);
  const box = useOneLineBox(column);
  const lineNames = useIssueNames(view.id);
  // Each drawn check's press, by its row's id in `rows`: true where the reader pressed its facts
  // open, false where they pressed them shut while the focus held them open, and no entry where
  // the focus alone decides. It is held here rather than in each check so the tree's keys and a
  // press on a statement's row press a check as its own words do. A row that is no longer drawn
  // forgets its press, as an unmounted row forgets its state.
  const [presses, setPresses] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  if (presses.size > 0 && [...presses.keys()].some((id) => !rows.includes(id))) {
    setPresses(new Map([...presses].filter(([id]) => rows.includes(id))));
  }
  const press = useCallback((id: string, pressed: boolean | undefined) => {
    setPresses((held) => {
      if (held.get(id) === pressed) return held;
      const next = new Map(held);
      if (pressed === undefined) next.delete(id);
      else next.set(id, pressed);
      return next;
    });
  }, []);
  /** A press of a group's control: the group draws its next 50 checks before the press returns,
   *  and the focus goes to the first of them, the row the reader came for, whether the control
   *  stays or goes, rather than fall to the page as the last press takes the control away. */
  const showMore = useCallback((id: string, at: number) => {
    flushSync(() => setPages((held) => new Map(held).set(id, at + GROUP_PAGE)));
    const first = tree.current
      ?.querySelector(`[data-group="${CSS.escape(id)}"]`)
      ?.querySelectorAll<HTMLElement>(ENTRY_ROW)[at];
    const row = first?.dataset.verificationRow;
    if (first === undefined || row === undefined) return;
    setRovingId(row);
    moveToRow(first);
  }, []);
  /** Each check row a press on `row` reaches, by its id in `rows`, and whether its facts are
   *  drawn, by the focus or by a press, as its row says (`aria-expanded`): a check's own row,
   *  or each check a statement's group draws whole. Each row element carries its own id
   *  (`data-verification-row`), so no id is read from where its row stands among the others. */
  const checksOf = (row: HTMLElement): { drawn: boolean; id: string }[] => {
    const reached = row.matches(CHECK_ROW)
      ? [row]
      : row.matches(STATEMENT_ROW)
        ? [...row.querySelectorAll<HTMLElement>(CHECK_ROW)]
        : [];
    return reached.flatMap((check) => {
      const id = check.dataset.verificationRow;
      return id === undefined
        ? []
        : [{ drawn: check.getAttribute("aria-expanded") === "true", id }];
    });
  };
  /** Enter on a check's row or a statement's: each check's facts opened, or each shut where all
   *  of them are drawn. On a check's row that is the press its words take, the opposite of what
   *  is drawn. The answer is whether the row reached a check. */
  const pressChecks = (row: HTMLElement): boolean => {
    const reached = checksOf(row);
    const open = !reached.every((check) => check.drawn);
    for (const check of reached) press(check.id, open);
    return reached.length > 0;
  };
  /** `o`, on a row or on a control inside it: the facts of each check it reaches kept drawn once
   *  the focus leaves, or let go where the reader kept them, as the outline's `o` keeps a row's
   *  body open. The answer is whether the row reached a check. */
  const keepChecks = (row: HTMLElement): boolean => {
    const reached = checksOf(row);
    for (const check of reached) {
      press(check.id, presses.get(check.id) === true ? undefined : true);
    }
    return reached.length > 0;
  };
  // The tree's keys, which are the outline's. The page's keymap listens on `window` and leaves a
  // key a handler held back, so this handler holds back each key it acts on, and only those:
  // every other key reaches the keymap.
  const keyDown = (event: KeyboardEvent<HTMLElement>) => {
    // A key with Ctrl, Alt or Meta is the browser's or another binding's; a key that goes on
    // with a chord the reader began is the keymap's, so `t k` from inside the view turns it
    // off; and a key a control inside a row held back is that control's.
    if (event.altKey || event.ctrlKey || event.metaKey || event.defaultPrevented) return;
    if (appKeymap.pending() !== "") return;
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    // A key typed into a field or into text the reader edits is typing. The view draws
    // neither; a field a row draws keeps its keys.
    if (target.isContentEditable || target.matches("input, select, textarea")) return;
    // A key the tree does nothing with reaches the keymap before the rows are read.
    const key = event.key;
    if (!TREE_KEYS.has(key)) return;
    // The row the focus is on, or the one that holds the control it is on: the innermost, so a
    // check's words and the links in them are the check's.
    const row = target.closest<HTMLElement>(TREE_ROW);
    if (row === null) return;
    // A key that moves to a row not drawn yet draws every group through it first
    // (`useRowChunks`): End to the last row, `j` and Down to the row after this one, which is the
    // first of the next group where this one ends its own.
    const here = row.dataset.verificationRow;
    if (key === "End") chunks.drawThrough(rows.length - 1);
    else if ((key === "j" || key === "ArrowDown") && here !== undefined) {
      chunks.drawThrough(rows.indexOf(here) + 1);
    }
    const elements = [...event.currentTarget.querySelectorAll<HTMLElement>(TREE_ROW)];
    const at = elements.indexOf(row);
    if (at === -1) return;
    const to = moveTarget(key, row, elements, at);
    if (to != null) {
      event.preventDefault();
      // The row the focus moves to takes the tree's one tab stop, so Tab back into the tree
      // lands on the row the reader left. It takes the focus as an outline's row does
      // (`moveToRow`), so Home on the first row or End on the last, which leave the focus where
      // it is, still bring that row back on screen where the reader scrolled it off.
      const id = to.dataset.verificationRow;
      if (id !== undefined) setRovingId(id);
      // In this following the address's row takes the stop no more (`keyMovedIn`).
      if (id !== undefined) setKeyMovedIn(following);
      moveToRow(to);
      return;
    }
    // Enter is the row's only on the row itself: on a control inside it, a link or a check's
    // words, it is that control's own.
    const acted =
      key === "Enter" ? target === row && pressChecks(row) : key === "o" && keepChecks(row);
    if (acted) event.preventDefault();
  };
  const drawnBody = (
    <div className={BODY} data-verification-body="" ref={column}>
      {/* Each line, the page's one line for a failed read (`FailedReadLine`): its words and a
          Retry that asks its read alone again. The view's own reads' lines stand in the body's
          own order whatever order the reads are given in, since the stage the view is drawn in
          gives the first line's Retry the focus when a line leaves with it. They stand over the
          tree and never in it: an alert inside a tree would break the tree's own structure of
          rows. Each stands in an element that names its read, so one read's line is found by
          that name. */}
      <NamedFailedReadLines lines={failedLines} nameAttribute="data-verification-unreadable" />
      {/* The page holds one tree on every address, and it holds everything the view draws: the
          issue's row and the groups, or in their place the one line that says the issue holds
          nothing to draw. While a read is out or has failed it holds nothing, and is still the
          tree `t k` and the stage focus; the stage hands a focus on it to a refused read's Retry,
          or to the tree's tab stop once the rows come (`ViewStage`). */}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        onKeyDown={keyDown}
        // Marks the tree while chunks of groups are still to come (`useRowChunks`), which a
        // browser row that reads the rows waits out (`row-chunks.ts`'s `ROWS_PENDING`).
        {...(chunks.pending ? { [ROWS_PENDING_ATTRIBUTE]: "" } : {})}
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {!answered ? null : !holds ? (
          <p className={`text-sm leading-5 ${pageQuietText}`} role="none" {...pageChrome}>
            {EMPTY_STATE_LINES.verification}
          </p>
        ) : (
          <>
            {/* The issue's row, inset as every other row of the view is (`ROW`, the group's
                heading), so the ring the focus draws around it stands off the header's words. */}
            <div
              aria-level={1}
              className="flex min-w-0 flex-col px-1.5 py-1"
              data-node-id={view.id}
              data-node-row=""
              data-verification-issue=""
              data-verification-row={view.id}
              role="treeitem"
              tabIndex={tabIndexFor(view.id)}
            >
              <VerificationHeader filter={filter} reading={issue} shown={filterWords} />
            </div>
            {/* What the body says where it draws no group under its header: the page's line for
                no match where the query matched nothing of the issue, whose header still says
                how the issue stands, and the page's line for a state where the one the reader
                narrowed to leaves no check: a state whose count is 0 is a choice too, as is one
                whose checks the query left out. */}
            {!matched || (on !== undefined && shown.length === 0 && loose.length === 0) ? (
              <p
                className={`mt-6 text-sm leading-5 ${pageQuietText}`}
                data-verification-none=""
                role="none"
                {...pageChrome}
              >
                {matched ? EMPTY_STATE_LINES.verification_no_check : EMPTY_STATE_LINES.no_match}
              </p>
            ) : null}
            <OneLineBoxContext.Provider value={box}>
              {groups.slice(0, groupsDrawn).map((one) => (
                <VerificationGroup
                  context={context.has(one.id)}
                  group={one}
                  head={heads.get(one.id)}
                  issueKey={view.id}
                  key={one.id}
                  lineNames={lineNames}
                  looseKept={drawn.looseKept}
                  numbers={numbers}
                  onMore={showMore}
                  onPress={press}
                  presses={presses}
                  roving={rovingId}
                  served={served}
                />
              ))}
            </OneLineBoxContext.Provider>
            {othersDrawn.map((node) => (
              <OtherRow key={node.id} node={node} tabIndex={tabIndexFor(node.id)} />
            ))}
          </>
        )}
      </div>
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/** The pages of a body whose reader pressed no group's control, and the nodes of an address that
 *  names none: one value each for every render. */
const NO_PAGES: ReadonlyMap<string, number> = new Map();
const NO_NAMED: ReadonlySet<string> = new Set();

/** The ids of the rows the tree draws, in the order they stand on the page: the issue's row,
 *  each statement's followed by each check its group draws, each check that serves no statement,
 *  and each other row. The tree's tab stop is one of them, and each row's element carries its id
 *  there as `data-verification-row`. */
function treeRows(
  issue: string,
  groups: readonly DrawnGroup<StatementReading>[],
  others: readonly TreeNode[]
): string[] {
  return [
    issue,
    ...groups.flatMap((group) => [
      ...(group.statement === undefined ? [] : [group.id]),
      ...group.entries.map(({ check, drawnUnder }) =>
        entryRowId(group.id, check.node.id, drawnUnder)
      ),
    ]),
    ...others.map((node) => node.id),
  ];
}

/** The id of a check's row in group `group`: the check's own node id where the group draws it
 *  whole, which it is drawn so in one place alone; and where it is the line that names the
 *  statement it stands whole under (`drawnUnder`), the group's id beside it, since a check drawn
 *  so under several statements is one such line under each. */
function entryRowId(group: string, check: string, drawnUnder: TreeNode | undefined): string {
  return drawnUnder === undefined ? check : `${group} ${check}`;
}

/** The id of the first row of `group`, which landing on the group puts the focus on: its
 *  statement's row, and for the checks that serve none, the row of their first check; undefined
 *  where the group draws none. */
function firstRowOf(group: DrawnGroup<DrawnStatement>): string | undefined {
  if (group.statement !== undefined) return group.id;
  const first = group.entries[0];
  return first === undefined
    ? undefined
    : entryRowId(group.id, first.check.node.id, first.drawnUnder);
}

/** The place in `rows` of the last row that draws node `id`: its own row, or for a check that
 *  serves several statements the last line that names where it stands whole (`entryRowId`), which
 *  stands after its whole row; -1 where no row draws it. */
function lastRowOf(
  rows: readonly string[],
  groups: readonly DrawnGroup<DrawnStatement>[],
  id: string
): number {
  let last = rows.indexOf(id);
  for (const group of groups) {
    for (const { check, drawnUnder } of group.entries) {
      if (drawnUnder === undefined || check.node.id !== id) continue;
      last = Math.max(last, rows.indexOf(entryRowId(group.id, id, drawnUnder)));
    }
  }
  return last;
}

/** How many of `groups`, from the first, the first `count` rows of the tree reach: a group is
 *  drawn whole once its first row stands among them, its checks and its control for the rest
 *  with it. The issue's own row stands first, then each group's rows, a statement's own and then
 *  one for each check it draws (`treeRows`). */
function groupsThrough(groups: readonly DrawnGroup<DrawnStatement>[], count: number): number {
  let start = 1;
  let reached = 0;
  for (const group of groups) {
    if (start >= count) break;
    reached += 1;
    start += (group.statement === undefined ? 0 : 1) + group.entries.length;
  }
  return reached;
}

/** What the body says of each read that failed before it first answered, in the outline's own
 *  words for that read (`STATE_LINES`): which checks serve each statement for the coverage read,
 *  the checks' results for the results read, and the Verification document for the blocks read,
 *  without which no check can be placed under the statement it serves. */
const UNREADABLE_LINES: Readonly<Record<VerificationRead, string>> = {
  blocks: STATE_LINES.verification_unreadable,
  coverage: STATE_LINES.coverage_unreadable,
  results: STATE_LINES.results_unreadable,
};

/** The body's measure: the width every view draws its content at (`pageColumn`), 14 px under what
 *  stands above it from 761 px up and 10 px below, with 120 px under it. It is the container a
 *  check's facts read their column's width from (`FACTS`). */
const BODY = `${pageColumn} @container mt-3.5 mb-[120px] flex min-w-0 flex-col max-[761px]:mt-2.5`;

/** A group, 24 px under the group or the header above it. */
const GROUP = "mt-6 min-w-0";

/** A check's row and every row a group draws under its heading: the column's whole width, 16 px
 *  of words from the next with a line between (design part 5.3). */
const ROW = `min-w-0 border-t px-1.5 py-2 ${pageLineBorder}`;

/**
 * Where a check's facts and a result's are drawn: at the row's width, and in a column under
 * 480 px each fact on a line of its own under its name (`NodeFacts.tsx`'s two columns become
 * one), so no fact is squeezed beside its name. The command's code breaks only where a shell lets
 * a word break, at a space, and inside a word only where the word alone is longer than the line
 * (`NodeFacts.tsx`'s `Command`; design part 5.3, survey V5).
 */
const FACTS = "mt-1 min-w-0 @max-[30rem]:[&_dl]:grid-cols-[minmax(0,1fr)]";

/** A group's control for the checks its pages do not draw yet ("10 more"): the page's control
 *  (design part 4), quiet, as the line of earlier results is. */
const MORE_CONTROL = `inline-flex items-center rounded-md text-sm leading-5 font-medium underline decoration-page-hair underline-offset-[3px] ${pageControlHeight} ${pageControlHitArea} ${pageMutedText} ${focusVisibleRing}`;

/** What a pointer's press inside a check's words or its results belongs to rather than to the
 *  row: a link or a button, whose press is its own (a link in the words, the copy control, the
 *  line of earlier results), and the drawn facts, where a reader reads and selects as in the
 *  facts beside the words. */
const OWN_PRESS = "a, button, [data-node-body]";

/** Whether a pointer's press belongs to a link, a button or the drawn facts inside the element
 *  that heard it (`OWN_PRESS`) rather than to that element. */
function pressIsOwn(event: MouseEvent<HTMLElement>): boolean {
  const owner = event.target instanceof Element ? event.target.closest(OWN_PRESS) : null;
  return owner !== null && event.currentTarget.contains(owner);
}

/** Every row of the tree, which it draws in the order `treeRows` names them, each carrying its
 *  id there as `data-verification-row`; a check's row, whole; a statement's row, which holds its
 *  group; and each check a group draws, whole or as its one line. */
const TREE_ROW = "[data-node-row]";
const CHECK_ROW = "[data-verification-check]";
const STATEMENT_ROW = "[data-verification-card]";
const ENTRY_ROW = "[data-verification-entry]";

/** Where each group the heading line names starts (`heading-line.tsx`): its own heading. */
const GROUP_HEADS = "[data-verification-body] [data-heading-line]";

/** The keys the tree's handler acts on, the outline's: `j`, `k`, the arrows, Home and End move,
 *  Enter presses and `o` keeps. Every other key is the page keymap's. */
const TREE_KEYS: ReadonlySet<string> = new Set([
  "j",
  "k",
  "ArrowDown",
  "ArrowUp",
  "Home",
  "End",
  "ArrowRight",
  "ArrowLeft",
  "Enter",
  "o",
]);

/** Where a key moves the focus from `row`, the `at`th of the tree's rows (`elements`): the next
 *  row or the one before, the first or the last, a statement's first check, or the statement a
 *  check is drawn under. Right and Left go nowhere from any other row, and no other key moves. */
function moveTarget(
  key: string,
  row: HTMLElement,
  elements: readonly HTMLElement[],
  at: number
): HTMLElement | null | undefined {
  switch (key) {
    case "j":
    case "ArrowDown":
      return elements[Math.min(at + 1, elements.length - 1)];
    case "k":
    case "ArrowUp":
      return elements[Math.max(at - 1, 0)];
    case "Home":
      return elements[0];
    case "End":
      return elements.at(-1);
    case "ArrowRight":
      return row.matches(STATEMENT_ROW) ? row.querySelector<HTMLElement>(ENTRY_ROW) : undefined;
    case "ArrowLeft":
      return row.matches(ENTRY_ROW)
        ? row.parentElement?.closest<HTMLElement>(STATEMENT_ROW)
        : undefined;
    default:
      return undefined;
  }
}

/** The issue and the block a check's reference names: the key of the issue whose Verification
 *  document holds it, and its block's id; undefined where its reference names no block of an
 *  issue. */
function checkBlock(node: Pick<TreeNode, "reference">): { block: string; key: string } | undefined {
  const route = node.reference === undefined ? undefined : parseNodeReference(node.reference);
  if (route === undefined || !("key" in route)) return undefined;
  const block = "block" in route ? route.block : undefined;
  return block === undefined ? undefined : { block: block.id, key: route.key };
}

/**
 * The view's header (design part 5.3): the issue's own checks, each once, "150 checks of this
 * issue"; the statements covered, "44 of 44 statements covered", where covered counts the checks
 * of child issues too, as the coverage read does; the one commit the issue's results are read at,
 * named here and nowhere else (root R17); then each state a check can be in and each a statement
 * can be in, by its shape, how many stand in it and its word - the states the view row's Filter
 * menu holds, with the same counts (`filter`); and while one of them is on, what the view shows
 * (design part 5). It is the issue's whatever a words query left of it, and holds no control.
 */
function VerificationHeader({
  filter,
  reading,
  shown,
}: {
  filter: ViewFilter;
  /** The issue's reading, the view with no query. */
  reading: VerificationReading;
  shown: FilterShown | undefined;
}): ReactNode {
  const checks = useMemo(() => eachCheckOnce(reading).length, [reading]);
  const statements = reading.statements.length;
  return (
    <div
      className={`flex min-w-0 flex-col gap-1 text-sm leading-5 ${pageMutedText}`}
      data-verification-header=""
      data-view-header=""
    >
      <p className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
        <span data-verification-own="">
          <span {...authorText}>{checks.toLocaleString()}</span>{" "}
          <span {...pageChrome}>
            {checks === 1 ? VERIFICATION_WORDS.own_one : VERIFICATION_WORDS.own_many}
          </span>
        </span>
        <span {...pageChrome}>·</span>
        <span data-verification-covered="">
          <span {...authorText}>{reading.covered.toLocaleString()}</span>{" "}
          <span {...pageChrome}>{VERIFICATION_WORDS.of}</span>{" "}
          <span {...authorText}>{statements.toLocaleString()}</span>{" "}
          <span {...pageChrome}>
            {statements === 1 ? NODE_TYPE_NAMES.requirement : CONTENTS_MARK_WORDS.statements}
          </span>{" "}
          <span {...pageChrome}>{VERIFICATION_WORDS.covered}</span>
        </span>
        {reading.commit === undefined ? null : (
          <>
            <span {...pageChrome}>·</span>
            <span data-verification-commit="">
              <span {...pageChrome}>{VERIFICATION_WORDS.results_at}</span>{" "}
              <code className={`font-mono break-all ${pageInkText}`} {...authorText}>
                {shortCommit(reading.commit)}
              </code>
            </span>
          </>
        )}
      </p>
      {filter.groups.map((group) => (
        <p
          className="flex min-w-0 flex-wrap items-center gap-x-3.5 gap-y-1"
          data-verification-states=""
          key={group.heading}
        >
          {group.states.map((state) => (
            <span
              className="inline-flex items-center gap-[5px]"
              data-verification-state-count={state.token}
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
              <span className={pageInkText} {...authorText}>
                {(state.count ?? 0).toLocaleString()}
              </span>
              <span {...pageChrome}>{state.word}</span>
            </span>
          ))}
        </p>
      ))}
      <FilterShownLine shown={shown} />
    </div>
  );
}

/** One count of a group's heading: how many of its checks it counts, and the words after it. */
interface HeadCount {
  readonly count: number;
  readonly key: string;
  readonly word: string;
}

/** What a group's heading says (`GroupHeading`) and the heading line under the view row says of
 *  it (`headingWords`): a statement's number, its first line as its author wrote it, and its
 *  counts; or for the checks that serve none, the page's own words and their count. */
interface GroupHead {
  readonly counts: readonly HeadCount[];
  readonly lead?: string;
  readonly pageWords: boolean;
  readonly words: string;
}

/** The heading of the group of the Checks index's `line`: a statement's checks by state, in the
 *  page's order of the states, and `children`, the checks of its child issues, where there are
 *  any ("2 failed · 7 no result · 17 in child issues"); the checks that serve no statement by
 *  their count, then by state. */
function groupHead(line: VerificationIndexLine, children: number): GroupHead {
  const states = line.states.map(
    ({ count, state }): HeadCount => ({
      count,
      key: state,
      word: VERIFICATION_WORDS.counted[state],
    })
  );
  if (line.node === undefined) {
    return {
      counts: [
        {
          count: line.checks,
          key: "checks",
          word: line.checks === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many,
        },
        ...states,
      ],
      pageWords: true,
      words: VERIFICATION_WORDS.serve_no_statement,
    };
  }
  return {
    counts:
      children > 0
        ? [...states, { count: children, key: "children", word: SPEC_WORDS.in_child_issues }]
        : states,
    ...(line.number === undefined ? {} : { lead: String(line.number) }),
    pageWords: false,
    words: lineWordsRaw(line.node),
  };
}

/** One count as a heading draws it: "2 failed". */
function countWords({ count, word }: HeadCount): string {
  return `${count.toLocaleString()} ${word}`;
}

/** A group's heading as the heading line under the view row takes it (`HeadingWords`): a
 *  statement's counts each one part, said before its first line by the rule of a line that says a
 *  state (`stated`), as the group's own heading says them; the checks that serve no statement
 *  with their counts as one part after their words, which gives way whole. */
function headingWords(head: GroupHead): HeadingWords {
  const counts = head.pageWords
    ? head.counts.length === 0
      ? []
      : [
          {
            key: "counts",
            words: head.counts.map(countWords).join(` ${CONTROL_LABELS.target_separator} `),
          },
        ]
    : head.counts.map((part) => ({ key: part.key, words: countWords(part) }));
  return {
    counts,
    ...(head.lead === undefined ? {} : { lead: head.lead }),
    pageWords: head.pageWords,
    stated: !head.pageWords,
    words: head.words,
  };
}

/** The pixels a heading spends on its sides: its own side padding and its link's. */
const HEADING_PADDING = 12 + 8;

/** The list's one-line box (`useOneLineBox`), which a group's heading alone reads. It reaches the
 *  headings through this context and not as a prop of the groups: the box is read in the layout
 *  phase of the commit that first draws the list, and again at every resize and every face that
 *  finishes loading, and as a prop it drew every group again with every check row of it, before
 *  the first paint, to change the headings alone. */
const OneLineBoxContext = createContext<OneLineBox | undefined>(undefined);

/**
 * A group's one-line heading (design part 5.3). A statement's says its state before its first
 * line (the architect's rulings 2 and 3, `statedLine`): its number in bold, whole; its checks'
 * counts by state in the header's order, with its child issues' checks after them, as one run of
 * words ("2 failed · 7 no result · 17 in child issues"), each count whole; then its first line,
 * cut to the room left (`oneLineCut`), keeping at least a third of the line, with every reference
 * in it named as the outline names it (`referenceStandIns`); the whole line a link to the
 * statement in Spec (`to`). Where the counts do not fit beside that third, they give way from the
 * end, "in child issues" first and "failed" last, an ellipsis after the last drawn, every count
 * in the link's text for a reader of the page's text (`CountsRun`). The checks that serve none are
 * headed by the page's words and their counts after them, which give way whole where they do not
 * fit beside the words (`headingLineCut`). While a state of the Filter menu is on, the counts are
 * the group's own checks in that state ("3 cannot tell"), and no heading repeats the Filter's
 * words, which the view's header says alone (the architect's ruling 8). It stands at the top of
 * its group, and is the element whose passing under the view row brings the heading line, which
 * names the group in its place (`GROUP_HEADS`). It stands in the room the line leaves around its
 * press (`LINE_SPACE`), so it is as tall as the line, and the first check of a group brought to
 * the column's top is not under the line that names the group.
 */
function GroupHeading({
  head,
  id,
  lineNames,
  to,
}: {
  head: GroupHead;
  id: string;
  lineNames: LineNames;
  to: string | undefined;
}): ReactNode {
  const box = useContext(OneLineBoxContext);
  const drawn = useMemo(() => {
    if (head.pageWords) {
      const cut = headingLineCut({
        box,
        lead: undefined,
        lineNames,
        marked: false,
        padding: HEADING_PADDING,
        pageWords: true,
        parts:
          head.counts.length === 0
            ? []
            : [head.counts.map(countWords).join(` ${CONTROL_LABELS.target_separator} `)],
        words: head.words,
      });
      return { counts: cut.after ? head.counts.length : 0, line: cut.line };
    }
    const stated = statedLine({
      box,
      lead: head.lead,
      lineNames,
      padding: HEADING_PADDING,
      pageWords: false,
      parts: head.counts.map((part) => ({ words: countWords(part) })),
      separator: COUNT_SEPARATOR,
      words: head.words,
    });
    return { counts: stated.parts, line: stated.line };
  }, [box, head, lineNames]);
  // The checks that serve none give their counts way whole, into the heading's text alone; a
  // statement's give way one at a time (`CountsRun`).
  const givenWay = head.pageWords && drawn.counts === 0;
  const counts =
    head.counts.length === 0 ? null : (
      <span
        className={
          givenWay
            ? "sr-only"
            : `inline-flex shrink-0 items-center text-xs leading-5 font-medium whitespace-nowrap ${pageQuietText}`
        }
        data-heading-counts=""
      >
        <CountsRun
          drawn={head.pageWords ? head.counts.length : drawn.counts}
          parts={head.counts.map((part) => ({
            key: part.key,
            node: (
              <>
                <span {...authorText}>{part.count.toLocaleString()}</span>{" "}
                <span {...pageChrome}>{part.word}</span>
              </>
            ),
          }))}
        />
      </span>
    );
  const words = (
    <>
      {head.lead === undefined ? null : (
        <span className="shrink-0 font-semibold" {...authorText}>
          {head.lead}
        </span>
      )}
      {head.pageWords ? null : counts}
      <span
        className="min-w-0 truncate"
        data-heading-words=""
        {...(head.pageWords ? pageChrome : authorText)}
      >
        {drawn.line}
      </span>
    </>
  );
  const parts = `inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-md px-1 ${pageControlHeight}`;
  return (
    <div className={`px-1.5 ${LINE_SPACE}`} data-heading-line={id}>
      {/* A measure the browser's own layout outruns - before the face has loaded - still keeps
          the line one line: what it cannot hold wraps to a line the box does not draw. */}
      <div
        className={`flex min-w-0 flex-wrap content-start items-center gap-x-1.5 overflow-clip text-sm leading-5 [overflow-clip-margin:4px] ${pageControlHeight} ${pageInkText}`}
      >
        {to === undefined ? (
          <span className={parts}>{words}</span>
        ) : (
          <Link className={`${parts} ${pageControlHitArea} ${focusVisibleRing}`} to={to}>
            {words}
          </Link>
        )}
        {head.pageWords ? counts : null}
      </div>
    </div>
  );
}

/**
 * One group the body draws: a statement's, or the checks that serve none (design part 5.3), with
 * its heading, each check its pages draw - whole, as the check's row, or as the one line that
 * names where it stands whole - and its control for the checks its pages do not draw yet, on a
 * line of its own under them: how many are left, which draws the next 50 of them; none where
 * every check is drawn. The control takes the group's id and its count of drawn checks, and not
 * the group, whose statement and checks are stored texts the control draws none of.
 *
 * It is drawn again only where one of its props changes (`memo`): a chunk of groups drawn after
 * the first (`useRowChunks`) would draw every group before it again as well. Its callbacks are
 * the body's own, the same from render to render, and each is called with this group's own id.
 */
const VerificationGroup = memo(function VerificationGroup({
  context,
  group,
  head,
  issueKey,
  lineNames,
  looseKept,
  numbers,
  onMore,
  onPress,
  presses,
  roving,
  served,
}: {
  /** Whether the group's statement is drawn as context. */
  context: boolean;
  group: DrawnGroup<DrawnStatement>;
  /** What the group's heading says (`GroupHead`); none where the index holds no line for it. */
  head: GroupHead | undefined;
  /** The issue the view is of (`Check`'s `issueKey`). */
  issueKey: string;
  lineNames: LineNames;
  /** The earlier results a words query kept of each check that serves no statement. */
  looseKept: ReadonlyMap<string, ReadonlySet<string>>;
  /** Each statement's number by its node id. */
  numbers: ReadonlyMap<string, number>;
  /** Draws the next page of a group's checks: its id and how many it draws now. */
  onMore: (id: string, drawn: number) => void;
  /** Sets one check's press (the body's `press`). */
  onPress: (row: string, pressed: boolean | undefined) => void;
  /** The reader's press on each check's row, by its id. */
  presses: ReadonlyMap<string, boolean>;
  /** The id of the row that holds the tree's one tab stop. */
  roving: string;
  served: ReadonlyMap<string, ServedStatement>;
}): ReactNode {
  const { entries, id, left, statement } = group;
  const heading =
    head === undefined ? null : (
      <GroupHeading
        head={head}
        id={id}
        lineNames={lineNames}
        to={statement === undefined ? undefined : blockPath(statement.node, "spec")}
      />
    );
  const rows = entries.map(({ check, drawnUnder }) => {
    const row = entryRowId(id, check.node.id, drawnUnder);
    if (drawnUnder !== undefined) {
      return (
        <DrawnUnder
          check={check}
          key={check.node.id}
          number={numbers.get(drawnUnder.id)}
          row={row}
          tabIndex={roving === row ? 0 : -1}
        />
      );
    }
    return (
      // Keyed by the check alone: a new result recorded or withdrawn while the reader is in the
      // view draws the same row again, so the focus on its words, a link in them or its facts
      // stays where it is, and so do the earlier results the reader opened.
      <Check
        check={check}
        issueKey={issueKey}
        kept={(statement?.kept ?? looseKept).get(check.node.id)}
        key={check.node.id}
        loose={statement === undefined}
        onPress={onPress}
        pressed={presses.get(row)}
        row={row}
        served={served}
        tabIndex={roving === row ? 0 : -1}
      />
    );
  });
  const more =
    left === 0 ? null : (
      <div className={ROW}>
        <ShowMore
          className={MORE_CONTROL}
          fetching={false}
          hasMore={true}
          onFetch={() => onMore(id, entries.length)}
        >
          <span {...pageChrome}>
            <span {...authorText}>{left.toLocaleString()}</span> {VERIFICATION_WORDS.more}
          </span>
        </ShowMore>
      </div>
    );
  if (statement === undefined) {
    return (
      <div className={GROUP} data-group={id} data-verification-loose-group="">
        {heading}
        {rows}
        {more}
      </div>
    );
  }
  return (
    <Statement
      context={context}
      heading={heading}
      more={more}
      rows={rows}
      statement={statement}
      tabIndex={roving === id ? 0 : -1}
    />
  );
});

/**
 * One statement's group (design part 5.3): its heading, its gaps in full as the group's first
 * line ("No check serves this statement", root R10), each check its pages draw, the control for
 * the rest, and, where the coverage read counts checks for it beyond every one of the issue's own
 * that serve it, those behind the control included, one line that counts them: they serve it from
 * child issues, and no read of this build names which, so the view draws none of them. Its text,
 * its state and its parent are Spec's, and the heading's link goes there.
 *
 * It is a row of the tree, and its checks are one group of rows under it, drawn open; a
 * statement whose group draws no check holds no group and so says nothing of being open. Enter
 * on it opens the facts of each check it draws whole, or shuts them where all of them are drawn.
 * How it stands is the issue's reading of it, whatever a words query left of its checks, and
 * its row says so (`data-statement-state`) for the reader of the page's own marks.
 */
function Statement({
  context,
  heading,
  more,
  rows,
  statement,
  tabIndex,
}: {
  context: boolean;
  heading: ReactNode;
  /** Its group's control for the checks its pages do not draw yet. */
  more: ReactNode;
  /** The rows of the checks its group draws. */
  rows: readonly ReactNode[];
  statement: DrawnStatement;
  /** 0 where this row holds the tree's one tab stop, and -1 everywhere else. */
  tabIndex: 0 | -1;
}): ReactNode {
  const node = statement.node;
  return (
    <div
      aria-expanded={rows.length === 0 ? undefined : true}
      aria-level={1}
      className={GROUP}
      data-group={node.id}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-statement-state={statement.state}
      data-verification-card=""
      data-verification-row={node.id}
      role="treeitem"
      tabIndex={tabIndex}
    >
      {heading}
      {node.gaps.length === 0 ? null : (
        <div className="px-1.5 pb-2">
          <Gaps node={node} />
        </div>
      )}
      {rows.length === 0 ? null : (
        // biome-ignore lint/a11y/useSemanticElements: a treeitem owns its child rows through a group, and a fieldset groups form fields.
        <div className="flex min-w-0 flex-col" role="group">
          {rows}
        </div>
      )}
      {more}
      {statement.elsewhere > 0 ? (
        <p
          className={`${ROW} text-xs leading-5 break-words ${pageQuietText}`}
          data-verification-children=""
          {...pageChrome}
        >
          <span {...authorText}>{statement.elsewhere.toLocaleString()}</span>{" "}
          {statement.elsewhere === 1
            ? VERIFICATION_WORDS.children_one
            : VERIFICATION_WORDS.children_many}
        </p>
      ) : null}
    </div>
  );
}

/** A statement a check serves, as its line of the other statements it serves names it: its
 *  number, and the address of its place in Spec. */
interface ServedStatement {
  readonly number: number;
  readonly to: string;
}

/**
 * One check, whole (design part 5.3): its words, with its state, by a word and a shape, and its
 * latest result's day at its first line's right end, and no commit; one line of 12 px under them
 * with its issue's key where it is a child's, its surface, its `when` in words, the other
 * statements it serves, each by its number as a link to it, and its gaps; its latest result whole,
 * marked where the check's state stands on it; and its earlier results as one line with their
 * count, which opens them in place, the result the check's state stands on marked wherever it is
 * drawn. It is the issue's reading of the check under a words query too (`keptChecks`), so its
 * state, its latest result and the count on its line are those the view with no query draws. An
 * earlier result the query kept is drawn under the latest with the line still shut, and no other
 * earlier result is, so the view draws no result the reader neither kept by the query nor opened;
 * the line opens them all, each drawn once.
 *
 * The facts of the check and of its results are drawn while the reader's focus is anywhere in
 * the row - its words, a link in them, its facts, its results, the line of earlier results or
 * the row itself - and while the reader has pressed them open, which is the rule the outline
 * draws a focused node's body by. A pointer's press on the words or on the results, or Enter or
 * Space on the words, opens them where they are shut and shuts them where they are open, the
 * focus inside or not, so the row says what it does (`aria-expanded`) and does it; a press on a
 * link or a button of the row is that control's own. The words are a tab stop with no role: their
 * links are tab stops too, and no control holds another. So a reader reaches every fact of a
 * check and of its results by the keyboard alone.
 *
 * It is a row of the tree: a row of the group under the statement it is drawn whole under, or,
 * for a check that serves no statement, a row of the tree's own (`loose`). The row says whether
 * its facts are drawn, which is what the tree's keys read: Enter on the row itself presses it as
 * its words do, Enter on its statement's row opens or shuts it with the statement's other checks,
 * and `o` keeps it open or lets it go (the body's `pressChecks` and `keepChecks`).
 */
function Check({
  check,
  issueKey,
  kept = NO_KEPT_RESULTS,
  loose,
  onPress,
  pressed,
  row,
  served,
  tabIndex,
}: {
  check: CheckReading;
  /** The issue the view is of: a check another issue's Verification document holds draws that
   *  issue's key. */
  issueKey: string;
  /** The ids of its earlier results a words query kept, which it draws under its latest result
   *  while its line of earlier results is shut (`keptChecks`); none with no query, and for a
   *  check the query kept no earlier result of. */
  kept: ReadonlySet<string> | undefined;
  /** Whether the check serves no statement, and so stands as a row of the tree itself. */
  loose: boolean;
  /** Sets this row's press (the body's `press`). */
  onPress: (row: string, pressed: boolean | undefined) => void;
  /** The reader's own press: open, shut, or neither, in which case the focus decides. */
  pressed: boolean | undefined;
  /** The row's id in the tree. */
  row: string;
  /** Each statement of the issue by its address, with its number and its place in Spec. */
  served: ReadonlyMap<string, ServedStatement>;
  /** 0 where this row holds the tree's one tab stop, and -1 everywhere else. */
  tabIndex: 0 | -1;
}): ReactNode {
  const [focusInside, setFocusInside] = useState(false);
  const [earlierShown, setEarlierShown] = useState(false);
  // Whether the facts were drawn when the pointer went down: the focus its press puts in the row
  // draws them before the click, and the click must shut only what was drawn before it.
  const drawnAtPress = useRef<boolean | undefined>(undefined);
  const node = check.node;
  const opened = pressed ?? focusInside;
  // The facts, which a press that opens them brings on the screen once they are drawn: under a
  // long check's words they opened 1,263 px under the press at 390 px and 1,590 px at 1440 px,
  // where a press changed nothing the reader could see, and the facts stood a press and a
  // scroll away (design part 5.3: one press away; part 1 reads that as on the same screen or
  // behind one press). The page's one rule places them (`bringOnScreen`): left where they stand
  // whole on the screen, else scrolled until their foot clears the box at the foot.
  const facts = useRef<HTMLDivElement>(null);
  const pressFacts = (pressing: boolean) => {
    onPress(row, pressing);
    if (!pressing) return;
    requestAnimationFrame(() => {
      if (facts.current !== null) bringOnScreen(facts.current);
    });
  };
  const pointerPress = (event: MouseEvent<HTMLElement>) => {
    const drawn = drawnAtPress.current ?? opened;
    drawnAtPress.current = undefined;
    if (pressIsOwn(event)) return;
    pressFacts(!drawn);
  };
  const markPress = () => {
    drawnAtPress.current = opened;
  };
  // The earlier results it draws, in their order: all of them where the reader opened their
  // line, else only those a words query kept (`kept`), with the line still shut, so a query that
  // keeps one of 26 results draws that one and not the 25 others. Opened, the line draws each
  // once, the kept ones among them, and shut again it leaves the kept ones drawn.
  const earlierDrawn = earlierShown
    ? check.earlier
    : kept.size === 0
      ? undefined
      : check.earlier.filter((result) => kept.has(result.id));
  const day = check.latest?.at === undefined ? "" : shortDay(check.latest.at);
  return (
    <div
      aria-expanded={opened}
      aria-level={loose ? 1 : 2}
      className={ROW}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={check.state}
      data-node-type={node.type}
      data-verification-check=""
      data-verification-entry=""
      data-verification-loose={loose ? "" : undefined}
      data-verification-row={row}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (to instanceof Node && event.currentTarget.contains(to)) return;
        setFocusInside(false);
        // A shut the reader pressed lasts while the focus stays; the next visit opens again.
        if (pressed === false) onPress(row, undefined);
      }}
      onFocus={() => setFocusInside(true)}
      role="treeitem"
      tabIndex={tabIndex}
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions: the words hold links that are tab
          stops of their own, so no role may make them a control that holds controls; the row's
          `aria-expanded` says what a press does. */}
      <div
        className={`flex min-w-0 items-baseline gap-2 text-sm leading-5 ${pageWordsText} ${focusVisibleRing}`}
        data-verification-check-words=""
        onClick={pointerPress}
        onKeyDown={(event: KeyboardEvent<HTMLElement>) => {
          // A key on a link in the words is the link's own.
          if (event.target !== event.currentTarget) return;
          if (event.key !== "Enter" && event.key !== " ") return;
          if (event.altKey || event.ctrlKey || event.metaKey) return;
          // Space presses the words and does not scroll the page.
          event.preventDefault();
          pressFacts(!opened);
        }}
        onMouseDown={markPress}
        // biome-ignore lint/a11y/noNoninteractiveTabindex: a check's words are a tab stop of the view.
        tabIndex={0}
      >
        <span
          aria-hidden="true"
          className={`block size-[7px] shrink-0 translate-y-[-1px] rounded-full ${pageKindBullet.check}`}
        />
        <div className="flow-root min-w-0 flex-1">
          {check.state === undefined ? null : <Standing day={day} state={check.state} />}
          <div className="min-w-0 break-words" data-node-words="">
            <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
          </div>
        </div>
      </div>
      <CheckLine issueKey={issueKey} node={node} served={served} />
      {opened ? (
        <div className={FACTS} data-node-body="" ref={facts}>
          <NodeFacts facts={node.facts} tabStops />
        </div>
      ) : null}
      {/* biome-ignore lint/a11y/noStaticElementInteractions lint/a11y/useKeyWithClickEvents: a
          pointer's way to the press the check's words take by Enter or Space; the results are no
          control of their own. */}
      <div className="min-w-0" onClick={pointerPress} onMouseDown={markPress}>
        {check.latest === undefined ? null : (
          <Result
            opened={opened}
            result={check.latest}
            stands={check.standsOn === check.latest.id}
          />
        )}
        {check.earlier.length === 0 ? null : (
          // The press leaves the focus where it is: the focus a pointer's press puts in the row
          // draws the latest result's facts above this line, which moves it from under the
          // pointer before the press ends, and the click then opens the facts and not the earlier
          // results this line opens in place. It is the page's control (design part 4), and its
          // count and words are one run of text in it, so the flex box it is keeps the space
          // between them.
          <button
            aria-expanded={earlierShown}
            className={`mt-1 inline-flex items-center text-xs leading-5 font-medium underline decoration-page-hair underline-offset-[3px] ${pageControlHeight} ${pageControlHitArea} ${pageQuietText}`}
            data-verification-earlier=""
            onClick={() => setEarlierShown(!earlierShown)}
            onMouseDown={(event) => event.preventDefault()}
            type="button"
            {...pageChrome}
          >
            <span>
              <span {...authorText}>{check.earlier.length.toLocaleString()}</span>{" "}
              {check.earlier.length === 1
                ? VERIFICATION_WORDS.earlier_one
                : VERIFICATION_WORDS.earlier_many}
            </span>
          </button>
        )}
        {earlierDrawn?.map((result) => (
          <Result
            key={result.id}
            opened={opened}
            result={result}
            stands={check.standsOn === result.id}
          />
        ))}
      </div>
    </div>
  );
}

/** What a result kept by no query keeps: nothing, one value for every render. */
const NO_KEPT_RESULTS: ReadonlySet<string> = new Set();

/** A check's state, by its word and its shape, and its latest result's day, at the right end of
 *  its first line, where its words wrap under them; the commit is the header's alone. */
function Standing({
  day,
  state,
}: {
  day: string;
  state: NonNullable<CheckReading["state"]>;
}): ReactNode {
  return (
    <span
      className={`float-right ml-3 inline-flex items-center gap-1.5 text-xs leading-5 font-semibold whitespace-nowrap ${checkTone(state)}`}
      data-check-standing=""
    >
      {/* The word beside it names the shape. */}
      <NodeGlyph className="size-3.5 shrink-0" token={GLYPH_TOKENS.states.check[state]} />
      <span data-node-state={state} {...pageChrome}>
        {NODE_STATE_WORDS.check[state]}
      </span>
      {day === "" ? null : (
        <>
          <span className={pageQuietText} {...pageChrome}>
            {CONTROL_LABELS.target_separator}
          </span>
          <span className={`font-normal ${pageQuietText}`} data-node-time="" {...authorText}>
            {day}
          </span>
        </>
      )}
    </span>
  );
}

/** A check's one line of 12 px under its words (design part 5.3): its issue's key where another
 *  issue's Verification document holds it (root R2), its surface, its `when` in words, the other
 *  statements it serves (`AlsoServes`) and each gap it carries, in full ("This check names no
 *  statement it serves", root R10), a dot between each two; nothing where it holds none. */
function CheckLine({
  issueKey,
  node,
  served,
}: {
  issueKey: string;
  node: TreeNode;
  served: ReadonlyMap<string, ServedStatement>;
}): ReactNode {
  const fact = (name: string) => node.facts.find((one) => one.name === name)?.value ?? "";
  const owner = checkBlock(node)?.key;
  const surface = fact("surface");
  const when = fact("when");
  const parts: { readonly key: string; readonly part: ReactNode }[] = [
    ...(owner === undefined || owner === issueKey
      ? []
      : [{ key: "issue", part: <span {...authorText}>{owner}</span> }]),
    ...(surface === ""
      ? []
      : [
          {
            key: "surface",
            part: (
              <span
                className={`font-semibold ${pageKindTag.check}`}
                data-check-surface=""
                {...authorText}
              >
                {surface}
              </span>
            ),
          },
        ]),
    ...(when === "" ? [] : [{ key: "when", part: <span {...pageChrome}>{when}</span> }]),
    ...(node.alsoUnder.some((chip) => served.has(chip.ref))
      ? [{ key: "serves", part: <AlsoServes chips={node.alsoUnder} served={served} /> }]
      : []),
    ...node.gaps.map((gap) => ({
      key: `gap ${gap}`,
      part: (
        <span
          className={`font-semibold ${pageFailedText}`}
          data-gap=""
          data-gap-kind={gap}
          {...pageChrome}
        >
          {GAP_LINES[gap]}
        </span>
      ),
    })),
  ];
  if (parts.length === 0) return null;
  return (
    <p
      className={`mt-0.5 min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}
      data-check-line=""
    >
      {parts.map(({ key, part }, at) => (
        <Fragment key={key}>
          {at === 0 ? null : <span {...pageChrome}> {CONTROL_LABELS.target_separator} </span>}
          {part}
        </Fragment>
      ))}
    </p>
  );
}

/** The other statements a check serves, each by its number as a link to it in Spec (design part
 *  5.3, part 5.4: a statement's text is Spec's): "Also serves 8, 9, 10". The view draws the check
 *  whole under one of its statements and as one line under each other, and the tree names each
 *  other one in `alsoUnder`. A statement the issue's reading holds no number for is left out, a
 *  comma stands only between two drawn, and the line is drawn only where one is. */
function AlsoServes({
  chips,
  served,
}: {
  chips: readonly NodeChip[];
  served: ReadonlyMap<string, ServedStatement>;
}): ReactNode {
  const named = chips.flatMap((chip) => {
    const statement = served.get(chip.ref);
    return statement === undefined ? [] : [{ ref: chip.ref, ...statement }];
  });
  return (
    // By touch each number is a link that stands on its own, a target of 44 px that no other
    // overlaps (design part 4): the line lays them out 8 px apart, one line 44 px under the next.
    <span
      className="any-pointer-coarse:inline-flex any-pointer-coarse:flex-wrap any-pointer-coarse:items-baseline any-pointer-coarse:gap-x-2 any-pointer-coarse:gap-y-2"
      data-check-also-serves=""
    >
      <span {...pageChrome}>{VERIFICATION_WORDS.also_serves} </span>
      {named.map((statement, at) => (
        <Fragment key={statement.ref}>
          {at === 0 ? null : <span {...pageChrome}>, </span>}
          <Link
            className={`underline decoration-page-hair underline-offset-[3px] ${pageLinkTarget}`}
            to={statement.to}
            {...authorText}
          >
            {statement.number}
          </Link>
        </Fragment>
      ))}
    </span>
  );
}

/**
 * A check under a statement other than the one the view draws it whole under (design part 5.3):
 * one line, its id as a reference chip that leads to its whole row in this view, "drawn under"
 * and that statement's number, and its state by its word and shape. So each check stands whole in
 * one place and under every statement it serves. It is a row of its statement's group, and holds
 * no facts of its own.
 */
function DrawnUnder({
  check,
  number,
  row,
  tabIndex,
}: {
  check: CheckReading;
  /** The number of the statement it is drawn whole under. */
  number: number | undefined;
  row: string;
  tabIndex: 0 | -1;
}): ReactNode {
  const { pathname, search } = useLocation();
  const block = useMemo(() => checkBlock(check.node)?.block, [check.node]);
  return (
    <div
      aria-level={2}
      className={`${ROW} flex flex-wrap items-center gap-x-2 text-xs leading-5 ${pageQuietText}`}
      data-node-id={check.node.id}
      data-node-row=""
      data-node-state={check.state}
      data-node-type={check.node.type}
      data-verification-drawn-under=""
      data-verification-entry=""
      data-verification-row={row}
      role="treeitem"
      tabIndex={tabIndex}
    >
      {block === undefined ? null : (
        <span data-node-chip="">
          {/* The address of this view as the reader has it, its words and its state kept, with
              the check's block as its fragment, which lands on its whole row. */}
          <Link
            className={`inline-flex items-center font-medium whitespace-nowrap underline decoration-page-bullet underline-offset-[3px] ${pageControlHeight} ${pageControlHitArea} ${pageMutedText}`}
            data-chip-name=""
            to={`${pathname}${search}${blockFragment(block)}`}
            {...authorText}
          >
            {block}
          </Link>
        </span>
      )}
      {/* A space between each two parts, which the flex box does not draw and a reader of the
          row's text hears. */}{" "}
      {number === undefined ? null : (
        <span>
          <span {...pageChrome}>{VERIFICATION_WORDS.drawn_under}</span>{" "}
          <span className="font-semibold" {...authorText}>
            {number}
          </span>
        </span>
      )}{" "}
      {check.state === undefined ? null : (
        <span
          className={`inline-flex items-center gap-1.5 font-semibold ${checkTone(check.state)}`}
        >
          <NodeGlyph className="size-3.5 shrink-0" token={GLYPH_TOKENS.states.check[check.state]} />
          <span data-node-state={check.state} {...pageChrome}>
            {NODE_STATE_WORDS.check[check.state]}
          </span>
        </span>
      )}
    </div>
  );
}

/** One result of a check, whole, in 14 px (design part 5.3): whether the check's state stands on
 *  it, who recorded it and when, what it observed, and what it holds that no line has room for,
 *  in the body the check's row opens. What it observed is drawn as a node's own text is, through
 *  `RowText`, from the results read's reading of it (`observed_tree`) where the read sent one, so
 *  no stored text of the view is drawn as raw characters or parsed by the page. No commit is drawn
 *  for it, on its line or in its facts: the page names one commit for the issue's results, once,
 *  in the header, and a result recorded against another says so in its check's word, "Out of
 *  date". So the facts it opens leave out the `commit` fact `check-node-facts.ts`'s
 *  `resultFacts` gives every result. */
function Result({
  opened,
  result,
  stands,
}: {
  opened: boolean;
  result: TreeNode;
  stands: boolean;
}): ReactNode {
  return (
    <div
      className="mt-1 min-w-0"
      data-node-id={result.id}
      data-node-type={result.type}
      data-result-stands={stands ? "" : undefined}
      data-verification-result=""
    >
      <p className={`min-w-0 text-sm leading-5 [overflow-wrap:anywhere] ${pageMutedText}`}>
        {stands ? (
          <>
            <span className={`font-semibold ${pageInkText}`} {...pageChrome}>
              {VERIFICATION_WORDS.stands}
            </span>
            <span {...pageChrome}> {CONTROL_LABELS.target_separator} </span>
          </>
        ) : null}
        <Author actor={result.author} />
        {result.at === undefined ? null : (
          <>
            <span {...pageChrome}> {CONTROL_LABELS.target_separator} </span>
            <span className="whitespace-nowrap" data-node-time="" {...authorText}>
              {shortDay(result.at)}
            </span>
          </>
        )}
      </p>
      {result.text === "" ? null : (
        <div
          className={`min-w-0 text-sm leading-5 break-words ${pageWordsText}`}
          data-node-words=""
        >
          <RowText markdown={result.text} tabStops tree={result.tree} />
        </div>
      )}
      {opened ? (
        <div className={FACTS} data-node-body="">
          <NodeFacts facts={result.facts.filter((fact) => fact.name !== "commit")} tabStops />
        </div>
      ) : null}
    </div>
  );
}

/** Who made something, by a name and a shape, as every other row of the page draws an author: a
 *  person by their login, an agent by its role's word as the outline's rows name one
 *  (`agent-role.ts`), never an identifier, and the page's own words where the model holds none.
 *  An agent's whole title is drawn nowhere in the view, which opens no body that would give it. */
function Author({ actor }: { actor: Actor | undefined }): ReactNode {
  const agentText = useAgentText();
  const kind = authorKind(actor);
  const name = agentText.author(actor);
  return (
    <span className="inline-flex min-w-0 items-center gap-1" data-node-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
      <span className="min-w-0 break-words" {...(actor === undefined ? pageChrome : authorText)}>
        {actor === undefined
          ? CONTROL_LABELS.unknown_author
          : kind === "agent"
            ? agentRoleWord(name)
            : name}
      </span>
    </span>
  );
}

/** Each gap a statement carries, said in full: a statement no check serves, and one a decision
 *  says it shaped that says it came from somewhere else (root R10). */
function Gaps({ node }: { node: TreeNode }): ReactNode {
  return (
    <>
      {node.gaps.map((gap) => (
        <p
          className={`min-w-0 text-xs leading-[18px] font-semibold ${pageFailedText}`}
          data-gap=""
          data-gap-kind={gap}
          key={gap}
          {...pageChrome}
        >
          {GAP_LINES[gap]}
        </p>
      ))}
    </>
  );
}

/** A row the filter kept that is neither a statement nor a check: a node an address named,
 *  which outranks the filter. It is drawn by its kind and its words, so nothing the filter drew
 *  is lost. It is a row of the tree, as a check that serves no statement is. The links in its
 *  words are tab stops, as every control of the view is: the tree's keys move between rows and
 *  reach no link inside one. A comment or a message its author corrected carries its mark as the
 *  outline's row does (INFRA-1523, R2 and R3): a deleted one draws the deleted line in place of
 *  its words (`DeletedLine`), from the delete and never from its text, which names the actor as
 *  no registry knows it and the time as stored; an edited one says ` · edited` after its kind
 *  (`EditedMark`), outside its words, as the outline's row says it in its margin. */
const OtherRow = memo(function OtherRow({
  node,
  tabIndex,
}: {
  node: TreeNode;
  tabIndex: 0 | -1;
}): ReactNode {
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  return (
    <div
      aria-level={1}
      className={`mt-6 ${ROW}`}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-verification-other=""
      data-verification-row={node.id}
      role="treeitem"
      tabIndex={tabIndex}
    >
      <p className={`text-xs leading-5 ${pageQuietText}`}>
        <span {...pageChrome}>{NODE_TYPE_NAMES[node.type]}</span>
        <EditedMark at={node.editedAt} marks={NODE_EDITED_MARKS} />
      </p>
      <div className={`min-w-0 text-[15px] leading-6 ${pageWordsText}`} data-node-words="">
        {deleted === null ? (
          <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
        ) : (
          <p className="break-words" {...authorText}>
            <DeletedLine deleted={deleted} />
          </p>
        )}
      </div>
      {node.parentLine === undefined ? null : (
        <NodeParentLine line={node.parentLine} spaced tabStops />
      )}
    </div>
  );
});
