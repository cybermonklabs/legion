import {
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import type { Actor, CheckBlock, CheckResult } from "../../../api/types";
import { Chip } from "../../../components/Chip";
import { shortCommit } from "../../../lib/commits";
import {
  pageFailedText,
  pageGuideBg,
  pageHairBg,
  pagePaperBg,
  pageStateText,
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
import {
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference } from "../../refs/routes";
import { appKeymap } from "../../shell/keymap";
import { agentRoleWord } from "../agent-role";
import { chipName } from "../first-line";
import { presetPath } from "../issue-address";
import type { NodeChip, TreeNode } from "../issue-tree";
import { NodeFacts } from "../NodeFacts";
import { NodeGlyph } from "../NodeGlyph";
import { NODE_EDITED_MARKS, NodeMarks } from "../NodeRow";
import { DeletedLine, NodeParentLine } from "../node-line";
import { shortDay } from "../node-time";
import { isOutlineKind, type OutlineKind } from "../outline/node-kind-tables";
import { neutralKindMark } from "../outline/node-marks";
import type { OutlineSource } from "../outline/outline-source";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import {
  authorKind,
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  RESULT_VERDICT_WORDS,
  STATE_LINES,
  type StatementState,
  VERIFICATION_WORDS,
} from "../page-words";
import { RowText } from "../RowText";
import { FailedReadLine } from "../slots/failed-read-line";
import { useAddressActed, useAddressLanding } from "../spec-filter/address-landing";
import { moveToRow } from "../useTreeKeymap";
import {
  type CheckReading,
  STATEMENT_STATES,
  type StatementReading,
  statementCounts,
  type VerificationReading,
  verificationReading,
} from "./statement-state";
import { projectVerificationItems, verificationItemsReading } from "./verification-items";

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

/** Verification is one nested reading flow at every width: whole statement words as proof
 * context, serving checks inside the statement, and the first 50 immutable results inside each
 * check. Paging reveals more results without folding earlier ones. Every placement keeps the
 * stored node id, while its row key identifies that placement for focus and keyboard movement.
 *
 * A canonical source replaces the legacy tree when supplied; it is never merged with legacy
 * placements. Both inputs use the same renderer and standing rules. Only eligible results select
 * the issue's named commit (D4); each observation still shows its actual commit and verdict.
 * Failed reads retain their own Retry lines and never produce a Passed state.
 */
export function VerificationFilterBody({
  addressActs,
  addressed,
  checks,
  context,
  historical = false,
  namesLine,
  published,
  reads,
  readsSettled = false,
  reveal,
  source,
  view,
  whole,
}: {
  /** The reader's acts since they followed the address: a controller their first act aborts,
   *  which the stage starts once for each following (`StageSlot`'s `ReaderActsWatch`) and the
   *  landing reads, as the Spec view's does (`SpecFilterBody`'s `addressActs`). None where the
   *  body is drawn without the stage, which then lands as where the reader made no act. */
  addressActs?: RefObject<AbortController | undefined>;
  /** The node the address names (`named`, its id) and the call told whether the body draws a row
   *  of it with the reader's chip applied (`tell`), before the browser paints and again as what
   *  it draws changes, once all three reads have answered (`slots/view-verification.tsx`). */
  addressed?: { readonly named: ReadonlySet<string>; readonly tell: (drawn: boolean) => void };
  /** The issue's checks with the results recorded against them, as the results read answers
   *  them (`GET /api/v1/issues/{key}/results`), which the page has already read for its tree. */
  checks: readonly CheckBlock[];
  /** The ids of the rows the filter draws as context, which under Verification is every
   *  statement (`presets.ts`). */
  context: ReadonlySet<string>;
  /** The names' line while the page's names reads stand failed (`outline-reads.ts`'s
   *  `useOutlineReads`), the outline's own: its words and a Retry that asks those reads again, and
   *  none while they do not stand failed. Every reference the rows and the parent lines draw
   *  waits on those names (`published`), so while they stand failed each is drawn as its address
   *  and "Also under" names nothing; the line says why. The body draws it over the tree after
   *  its own reads' lines, as the outline draws it after the lines of the reads its rows come
   *  from. */
  namesLine: OutlineReads["names"];
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws in the render that draws it
   *  (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a reference
   *  the page is asking for waits on the page's answer from a row's first render, rather than
   *  being read again by the row (R8). */
  published: PublishedReferences;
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
   *  (`addressActs`). */
  reveal?: string;
  /** The legacy results read is current-only. Never apply it to a pinned document version. */
  historical?: boolean;
  /** The canonical answer, when the shared outline reader holds it. Its child checks retain
   *  their owning issue and results, unlike a count-only legacy coverage response. */
  source?: OutlineSource;
  /** The tree as the Verification filter left it (`presetView`). */
  view: TreeNode;
  /** The Verification view with no words query, where a query is typed: what the issue holds,
   *  whatever the query left of it. The summary, the chips' counts, each statement's state and
   *  its count of checks elsewhere, and every check drawn are read from it. A query is typed
   *  where it is not empty once trimmed, as `presetView` reads it, so a query of spaces alone is
   *  none. Where none is typed it is `undefined`: the body reads all of that from `view`, and no
   *  result counts as kept by a query. */
  whole: TreeNode | undefined;
}): ReactNode {
  // The query's reading, which says which rows the body draws, and the issue's, which every row
  // drawn is read from and which says how the issue stands. With no query typed `whole` is not
  // given, and the two are one reading.
  const issueId = source?.pages[0]?.issue ?? view.id;
  const queried = whole !== undefined && source === undefined;
  const evidence = useMemo(() => (historical ? [] : checks), [checks, historical]);
  const read = useMemo(
    () =>
      source === undefined
        ? verificationReading({ checks: evidence, view })
        : verificationItemsReading(projectVerificationItems(source)),
    [evidence, source, view]
  );
  const issue = useMemo(
    () =>
      !queried || whole === undefined
        ? read
        : verificationReading({ checks: evidence, view: whole }),
    [evidence, queried, read, whole]
  );
  const statements = useMemo(() => drawnStatements(read, issue, queried), [issue, queried, read]);
  const table = useMemo(() => drawnTable(read, issue, queried), [issue, queried, read]);
  const matchedResults = useMemo(
    () =>
      new Set([
        ...statements.flatMap((statement) =>
          [...statement.kept.values()].flatMap((ids) => [...ids])
        ),
        ...[...table.kept.values()].flatMap((ids) => [...ids]),
      ]),
    [statements, table]
  );
  // Which state the reader narrowed the body to, as the picture's chips do; nothing is
  // narrowed until they press one.
  const [only, setOnly] = useState<StatementState | undefined>(undefined);
  const counts = useMemo(() => statementCounts(issue.statements), [issue]);
  const shown = useMemo(
    () => (only === undefined ? statements : statements.filter(({ state }) => state === only)),
    [only, statements]
  );
  const loose = only === undefined ? table.loose : NO_ROWS;
  const others = only === undefined ? table.others : NO_ROWS;
  // The issue's row is drawn where the issue holds a row of any kind, so an issue with no
  // statement and no check draws no row at all, only the page's line that it has no checks,
  // with a query typed or not. It is read from the issue's reading and not the query's: a query
  // that matches nothing keeps the summary, the legend and the chips of the whole issue, and the
  // flow says that the query left nothing.
  const holds = issue.statements.length > 0 || issue.loose.length > 0 || issue.others.length > 0;
  const matched = read.statements.length > 0 || read.loose.length > 0 || read.others.length > 0;
  // A stored check has one page extent across all its placements.
  const [windows, setWindows] = useState<ReadonlyMap<string, number>>(() => new Map());
  const shownResults = (check: CheckReading): number =>
    check.results.reduce(
      (extent, result, index) =>
        result.id === reveal || matchedResults.has(result.id)
          ? Math.max(extent, index + 1)
          : extent,
      windows.get(check.node.id) ?? 50
    );
  const shownChecks = (statement: StatementReading): number =>
    statement.checks.reduce(
      (extent, check, index) =>
        check.node.id === reveal || check.results.some((result) => result.id === reveal)
          ? Math.max(extent, index + 1)
          : extent,
      windows.get(`checks ${statement.node.id}`) ?? 50
    );
  const moreResults = (id: string) =>
    setWindows((held) => {
      const next = new Map(held);
      next.set(id, (held.get(id) ?? 50) + 50);
      return next;
    });
  // The rows are drawn once all three reads hold an answer, and not while one is out or failed.
  const answered = reads.state === "answered";
  const rows =
    answered && holds ? treeRows(issueId, shown, loose, others, shownResults, shownChecks) : [];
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
    const readings = [...shown.flatMap((statement) => statement.checks), ...loose];
    const nodes = [
      ...shown.map(({ node }) => node),
      ...readings.flatMap(({ node, results }) => [node, ...results]),
      ...others,
    ];
    addressed.tell(nodes.some(({ id }) => addressed.named.has(id)));
  }, [addressed, answered, loose, others, shown]);
  // Each statement of the issue by its address, named as every chip of the page names a block
  // (`chipName`): by the line the names store projects beside its name from the reading the page
  // published for it, its first block that holds words (`KnownReferences.lines`), which "Also
  // under" names a check's other statements by (`AlsoUnder`). Every statement a check is drawn
  // under is one of the issue's, whatever a query or a chip left of them; one the store holds no
  // line for yet is named by nothing until it does, as a chip draws nothing until its name comes.
  const { lines } = useKnownReferences();
  const statementNames = useMemo<ReadonlyMap<string, string>>(
    () =>
      new Map(
        issue.statements.flatMap(({ node: { reference } }): [string, string][] => {
          const line = reference === undefined ? undefined : lines.get(reference);
          return reference === undefined || line === undefined
            ? []
            : [[reference, chipName(parseNodeReference(reference), line)]];
        })
      ),
    [issue, lines]
  );
  // The row that holds the tree's one tab stop, by its id in `rows`: the issue's at first. A
  // row the reader's narrowing took out hands it back to the issue's row, in this render rather
  // than in an effect after it, so the tree is never drawn without its stop.
  // Once every read the page's tree is built from has settled, the row the address names takes
  // the stop, once per following of the address, only while the tree draws that row and only
  // where the reader has not acted since they followed the address, as the Spec view's does
  // (`SpecFilterBody`); a key the reader presses moves it on from there, Home to the issue's row
  // included, as from any row, and a narrowing that takes the row out hands it back to the
  // issue's row as above. With no address naming a row the stop is as it was.
  const [rovingId, setRovingId] = useState(issueId);
  if (rovingId !== issueId && !rows.includes(rovingId)) setRovingId(issueId);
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
    readsSettled && reveal !== undefined
      ? rows.find((row) => row === reveal || row.endsWith(` ${reveal}`))
      : undefined;
  const [stopGiven, setStopGiven] = useState<string | undefined>(undefined);
  const [keyMovedIn, setKeyMovedIn] = useState<string | undefined>(undefined);
  if (addressRow !== undefined && stopGiven !== `${following}:${addressRow}`) {
    setStopGiven(`${following}:${addressRow}`);
    if (keyMovedIn !== following && !acted) setRovingId(addressRow);
  }
  const tabIndexFor = (id: string): 0 | -1 => (id === rovingId ? 0 : -1);
  // An address that names a row puts the focus on it once every read the page's tree is built
  // from has settled, as the Spec view's does (`useAddressLanding`).
  const tree = useRef<HTMLDivElement>(null);
  useAddressLanding({
    acts: addressActs,
    drawn: rows.join(" "),
    id: addressRow === undefined ? undefined : reveal,
    tree,
  });
  // Each drawn check's press, by its row's id in `rows`: true where the reader pressed its facts
  // open, false where they pressed them shut while the focus held them open, and no entry where
  // the focus alone decides. It is held here rather than in each check so the tree's keys and a
  // press on a statement's words press a check as its own words do. A row that is no longer
  // drawn forgets its press, as an unmounted row forgets its state.
  const [presses, setPresses] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  if (presses.size > 0 && [...presses.keys()].some((id) => !rows.includes(id))) {
    setPresses(new Map([...presses].filter(([id]) => rows.includes(id))));
  }
  const press = (id: string, pressed: boolean | undefined) => {
    setPresses((held) => {
      if (held.get(id) === pressed) return held;
      const next = new Map(held);
      if (pressed === undefined) next.delete(id);
      else next.set(id, pressed);
      return next;
    });
  };
  /** Each check row a press on `row` reaches, by its id in `rows`, and whether its facts are
   *  drawn, by the focus or by a press, as `data-facts-open` says: a check's own row,
   *  or each check of a statement. Each row element carries its own id
   *  (`data-verification-row`), so no id is read from where its row stands among the others. */
  const checksOf = (row: HTMLElement): { drawn: boolean; id: string }[] => {
    const reached = row.matches(CHECK_ROW)
      ? [row]
      : row.matches(STATEMENT_ROW)
        ? [...row.querySelectorAll<HTMLElement>(CHECK_ROW)]
        : [];
    return reached.flatMap((check) => {
      const id = check.dataset.verificationRow;
      return id === undefined ? [] : [{ drawn: check.dataset.factsOpen === "true", id }];
    });
  };
  /** Enter on a check's row or a statement's, and a pointer's press on a statement's words: each
   *  check's facts opened, or each shut where all of them are drawn. On a check's row that is the
   *  press its words take, the opposite of what is drawn. The answer is whether the row reached a
   *  check. */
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
    const elements = [...event.currentTarget.querySelectorAll<HTMLElement>(TREE_ROW)];
    // The row the focus is on, or the one that holds the control it is on: the innermost, so a
    // check's words and the links in them are the check's, and a chip is the issue's.
    const row = target.closest<HTMLElement>(TREE_ROW);
    const at = row === null ? -1 : elements.indexOf(row);
    if (row === null || at === -1) return;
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
    // Enter is the row's only on the row itself: on a control inside it, a chip, a link or a
    // check's words, it is that control's own.
    const acted =
      key === "Enter" ? target === row && pressChecks(row) : key === "o" && keepChecks(row);
    if (acted) event.preventDefault();
  };
  const drawnBody = (
    <div className={BODY} data-verification-body="">
      {/* Each line, the page's one line for a failed read (`FailedReadLine`): its words and a
          Retry that asks its read alone again. The view's own reads' lines stand in the body's
          own order whatever order the reads are given in, since the stage the view is drawn in
          gives the first line's Retry the focus when a line leaves with it. They stand over the
          tree and never in it: an alert inside a tree would break the tree's own structure of
          rows. Each stands in an element that names its read, so one read's line is found by
          that name. */}
      {failedLines.map((line) => (
        <div data-verification-unreadable={line.key} key={line.key}>
          <FailedReadLine
            failure={line.failure}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        </div>
      ))}
      {!historical || source !== undefined ? null : (
        <p
          className={`mb-3 text-sm leading-5 ${pageQuietText}`}
          data-verification-historical=""
          {...pageChrome}
        >
          {VERIFICATION_WORDS.historical_results}
        </p>
      )}
      {/* The page holds one tree on every address, and it holds everything the view draws: the
          issue's row and the table, or in their place the one line that says the issue holds
          nothing to draw. While a read is out or has failed it holds nothing, and is still the
          tree `t k` and the stage focus; the stage hands a focus on it to a refused read's Retry,
          or to the tree's tab stop once the rows come (`ViewStage`). */}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        onKeyDown={keyDown}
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
            <div
              aria-level={1}
              className="flex min-w-0 flex-col"
              data-node-id={issueId}
              data-node-row=""
              data-verification-issue=""
              data-verification-row={issueId}
              role="treeitem"
              tabIndex={tabIndexFor(issueId)}
            >
              <Summary counts={counts} reading={issue} />
              <Chips
                counts={counts}
                onlyState={only}
                onPress={setOnly}
                total={issue.statements.length}
              />
            </div>
            <div className={TABLE} data-verification-flow="">
              {shown.map((statement) => (
                <Statement
                  context={source !== undefined || context.has(statement.node.id)}
                  key={statement.node.id}
                  onPress={press}
                  onPressChecks={pressChecks}
                  presses={presses}
                  statement={statement}
                  statementNames={statementNames}
                  tabIndexFor={tabIndexFor}
                  shownResults={shownResults}
                  moreResults={moreResults}
                  shownChecks={shownChecks(statement)}
                  moreChecks={() => moreResults(`checks ${statement.node.id}`)}
                />
              ))}
              {/* A query or state chip with no matching statement keeps the issue summary. */}
              {!matched || (only !== undefined && shown.length === 0) ? (
                <p
                  className={`${CELL} text-sm leading-5 ${pageQuietText}`}
                  data-verification-none=""
                  role="none"
                  {...pageChrome}
                >
                  {matched ? EMPTY_STATE_LINES.verification_none : EMPTY_STATE_LINES.no_match}
                </p>
              ) : null}
              {loose.map((check) => (
                <Check
                  check={check}
                  key={check.node.id}
                  loose={true}
                  onPress={press}
                  pressed={presses.get(check.node.id)}
                  row={check.node.id}
                  statementNames={statementNames}
                  tabIndex={tabIndexFor(check.node.id)}
                  shown={shownResults(check)}
                  moreResults={() => moreResults(check.node.id)}
                  tabIndexFor={tabIndexFor}
                />
              ))}
              {others.map((node) => (
                <OtherRow key={node.id} node={node} tabIndex={tabIndexFor(node.id)} />
              ))}
            </div>
          </>
        )}
      </div>
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/** What one part of the body draws of its checks, a statement's or the table's own after its
 *  statements (`keptChecks`). */
interface DrawnChecks {
  /** Each check drawn, as the issue's reading of it says it stands, in the order that reading
   *  holds them: the part's own checks and each check a result the query kept alone is drawn
   *  with. */
  readonly checks: readonly CheckReading[];
  /** Query-matched results by check id. A match beyond the initial page exposes that result
   *  and every result before it, without folding the other loaded observations. */
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  /** The ids of the results the query kept alone that are drawn with their check in `checks`,
   *  and so as no row of their own. */
  readonly lifted: ReadonlySet<string>;
}

/** A statement as the body draws it: the query's reading of it, with the state the issue's
 *  reading gives it, the count its line of checks elsewhere draws, and its checks as
 *  `keptChecks` draws them. */
interface DrawnStatement extends StatementReading {
  /** Each of its checks the query kept an earlier result of, with those results
   *  (`DrawnChecks.kept`). */
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  /** How many checks the coverage read counts for the statement beyond those the view with no
   *  query draws under it, which serve it from an issue under this one. At 0 or less the
   *  statement draws no line for them. */
  readonly elsewhere: number;
}

/**
 * Each statement of the query's reading (`read`), as the issue's reading (`issue`, the view with
 * no query) says it stands, so a query that leaves out a statement's own check never changes its
 * state, with its checks as `keptChecks` draws them. Its count of checks elsewhere is the checks
 * the coverage read counts for it less the distinct checks the issue's reading draws under it,
 * so a query never calls this issue's own checks "elsewhere". A statement the issue's reading
 * does not hold is read from the query's reading alone. With no query typed (`queried` false)
 * the two readings are one, which keeps no result: every result is a child of its check there,
 * and counted as kept each would be drawn.
 */
function drawnStatements(
  read: VerificationReading,
  issue: VerificationReading,
  queried: boolean
): DrawnStatement[] {
  const standing = new Map(issue.statements.map((statement) => [statement.node.id, statement]));
  return read.statements.map((statement) => {
    const held = standing.get(statement.node.id) ?? statement;
    const drawn = new Set(held.checks.map((check) => check.node.id)).size;
    const { checks, kept } = queried
      ? keptChecks(statement.checks, statement.node.children, held.checks)
      : { checks: statement.checks, kept: NO_KEPT_CHECKS };
    return {
      ...statement,
      checks,
      elsewhere: (held.node.counts?.checks ?? 0) - drawn,
      kept,
      state: held.state,
    };
  });
}

/** The rows the table draws of its own after its statements (`drawnTable`). */
interface DrawnTable {
  /** Each check that serves no statement, in the order the issue's reading holds them. */
  readonly loose: readonly CheckReading[];
  /** Each of those checks the query kept an earlier result of, with those results
   *  (`DrawnChecks.kept`). */
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  /** Each other row the query's reading holds but a result drawn with its check: a node an
   *  address named, which outranks the filter. */
  readonly others: readonly TreeNode[];
}

/**
 * The rows the table draws after its statements: each check that serves no statement, and each
 * other row of the query's reading (`read`). Under a query (`queried`) its checks are drawn as
 * `keptChecks` draws a statement's, from the issue's reading (`issue`) of them and in the order
 * that reading holds them: the query's own, and each one a result the query kept alone is lifted
 * from. Such a result stands at the top of the query's view with its check as its parent line,
 * where the query's reading holds it among its other rows; it is drawn with its check instead,
 * and not as a row of its own. With no query typed the two readings are one, and the rows are
 * drawn as they read.
 */
function drawnTable(
  read: VerificationReading,
  issue: VerificationReading,
  queried: boolean
): DrawnTable {
  if (!queried) return { kept: NO_KEPT_CHECKS, loose: read.loose, others: read.others };
  const { checks, kept, lifted } = keptChecks(read.loose, read.others, issue.loose);
  return { kept, loose: checks, others: read.others.filter((node) => !lifted.has(node.id)) };
}

/** No result was explicitly matched by a query. Ordinary 50-result paging still applies. */
const NO_KEPT_CHECKS: ReadonlyMap<string, ReadonlySet<string>> = new Map();

/** What a chip leaves of the loose checks and the other rows: one empty list for every render. */
const NO_ROWS: readonly never[] = [];

/** Keep each matched check's full standing and results from the unfiltered reading. A query
 * matching only a result lifts that result beside its check in the legacy filter; restore the
 * check here and mark the result so paging reaches it. Neither a query nor a state chip changes
 * what a check's evidence says. */
function keptChecks(
  own: readonly CheckReading[],
  rows: readonly TreeNode[],
  held: readonly CheckReading[]
): DrawnChecks {
  const kept = new Map<string, Set<string>>();
  const keep = (check: string, result: string) => {
    const results = kept.get(check);
    if (results === undefined) kept.set(check, new Set([result]));
    else results.add(result);
  };
  for (const check of own) {
    const latest = (held.find((one) => one.node.id === check.node.id) ?? check).latest;
    for (const result of [check.latest, ...check.earlier]) {
      if (result !== undefined && result.id !== latest?.id) keep(check.node.id, result.id);
    }
  }
  const ownIds = new Set(own.map((check) => check.node.id));
  // The ids of the checks drawn: the part's own, and each check a kept result is lifted from.
  const drawn = new Set(ownIds);
  const lifted = new Set<string>();
  for (const row of rows) {
    const parent = row.type === "result" ? row.parentLine?.id : undefined;
    if (parent === undefined || ownIds.has(parent)) continue;
    const check = held.find((one) => one.node.id === parent);
    if (check === undefined) continue;
    drawn.add(parent);
    lifted.add(row.id);
    if (check.latest?.id !== row.id) keep(parent, row.id);
  }
  const heldIds = new Set(held.map((check) => check.node.id));
  return {
    checks: [
      ...held.filter((check) => drawn.has(check.node.id)),
      ...own.filter((check) => !heldIds.has(check.node.id)),
    ],
    kept,
    lifted,
  };
}

/** The ids of the rows the tree draws, in the order they stand on the page: the issue's row,
 *  each statement followed by its checks, each check that serves no statement, and each other
 *  row. The tree's tab stop is one of them, and each row's element carries its id as
 *  `data-verification-row`. */
function treeRows(
  issue: string,
  statements: readonly StatementReading[],
  loose: readonly CheckReading[],
  others: readonly TreeNode[],
  shownResults: (check: CheckReading) => number,
  shownChecks: (statement: StatementReading) => number
): string[] {
  return [
    issue,
    ...statements.flatMap((statement) => [
      statement.node.id,
      ...statement.checks.slice(0, shownChecks(statement)).flatMap((check) => {
        const row = checkRowId(statement.node.id, check.node.id);
        return [
          row,
          ...check.results.slice(0, shownResults(check)).map((result) => `${row} ${result.id}`),
        ];
      }),
    ]),
    ...loose.flatMap((check) => [
      check.node.id,
      ...check.results
        .slice(0, shownResults(check))
        .map((result) => `${check.node.id} ${result.id}`),
    ]),
    ...others.map((node) => node.id),
  ];
}

/** The id of a check's row under a statement. A check that serves two statements is drawn
 *  under each, so its node's id names two rows, and the statement's id beside it names one. */
function checkRowId(statement: string, check: string): string {
  return `${statement} ${check}`;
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

/** The seven states a check can be in, in the order the page declares them. */
const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** The body's measure (the prototype's `.ver`): at 760 px and below the width of the element
 *  around it less 20 px, 10 px under what stands above it; from 761 px up 1180 px wide, or that
 *  width less 48 px where that is less, 22 px under it. At every width it stands in the middle of
 *  that element with 120 px under it. */
const BODY =
  "mx-auto mt-2.5 mb-[120px] flex w-full min-w-0 max-w-[calc(100%-20px)] flex-col min-[761px]:mt-[22px] min-[761px]:w-[1180px] min-[761px]:max-w-[calc(100%-48px)]";

/** One flow at every width. Only child groups indent; no requirement/check/result columns. */
const TABLE = "flex min-w-0 flex-col gap-4";
const ROW = `min-w-0 rounded-lg border ${pageLineBorder} ${pagePaperBg}`;
const CELL = "min-w-0 px-3 py-3";
const CHILD_GROUP = `ml-4 flex min-w-0 flex-col gap-4 border-l pl-3 ${pageLineBorder}`;
const RESULT_FACTS = "mt-1 min-w-0 [&_dl]:grid-cols-[fit-content(50%)_minmax(0,1fr)]";

/** Shared small headings used by Contents, the issue summary and the Spec body. */
export const CAP = `text-xs leading-4 font-semibold tracking-[0.08em] uppercase ${pageQuietText}`;
/** What a pointer's press inside a check's words, its latest result's cell or a statement's
 *  words belongs to rather than to the row: a link or a button, whose press is its own (a link
 *  in the words, the link of a statement's parent line, a statement's "more" control, the copy
 *  control, the line of earlier results), and the drawn facts, where a reader reads and selects
 *  as in the facts beside the words. */
const OWN_PRESS = "a, button, [data-node-body]";

/** Whether a pointer's press belongs to a link, a button or the drawn facts inside the element
 *  that heard it (`OWN_PRESS`) rather than to that element. */
function pressIsOwn(event: MouseEvent<HTMLElement>): boolean {
  const owner = event.target instanceof Element ? event.target.closest(OWN_PRESS) : null;
  return owner !== null && event.currentTarget.contains(owner);
}

/** Every row of the tree, which it draws in the order `treeRows` names them, each carrying its
 *  id there as `data-verification-row`; a check's row, in its statement's group or of the
 *  table's own; and a statement's row. */
const TREE_ROW = "[data-node-row]";
const CHECK_ROW = "[data-verification-check]";
const STATEMENT_ROW = "[data-verification-card]";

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
      return row.querySelector<HTMLElement>('[role="group"] > [role="treeitem"]');
    case "ArrowLeft":
      return row.parentElement?.closest<HTMLElement>(TREE_ROW);
    default:
      return undefined;
  }
}

/** The colour each state is drawn in, which repeats what its word and its shape already say:
 *  met in the passed green, not met in the failed red, unknown quiet. */
const STATEMENT_TONES: Readonly<Record<StatementState, string>> = {
  met: pageStateText.passed,
  not_met: pageStateText.failed,
  unknown: pageStateText.quiet,
};

/** The fill each state takes in the summary's bar, which is decoration: the counts beside it
 *  say the same in words. */
const STATEMENT_FILLS: Readonly<Record<StatementState, string>> = {
  met: "bg-page-passed",
  not_met: "bg-page-failed",
  unknown: pageHairBg,
};

/** How a check's state is coloured: the passed green and the failed red the page already draws
 *  a check in, and the quiet grey for the five that are neither. */
function checkTone(state: CheckState): string {
  if (state === "passed") return pageStateText.passed;
  return state === "failed" ? pageStateText.failed : pageStateText.quiet;
}

/**
 * The issue's covered count, statement states and unique-check states, independent of a words
 * query. The named-commit context appears once here; each result separately names the commit
 * it actually ran at. A shared check is counted once, not once per statement placement.
 */
function Summary({
  counts,
  reading,
}: {
  counts: Readonly<Record<StatementState, number>>;
  /** The issue's reading, the view with no query: its commit, its covered count, its statements,
   *  which the covered count is out of, and its checks, each counted once however many
   *  statements it serves. */
  reading: VerificationReading;
}): ReactNode {
  const { commit, covered } = reading;
  const total = reading.statements.length;
  // How many of the issue's checks stand in each state, counted once for each reading rather
  // than once for each state the legend draws.
  const inState = useMemo(() => {
    const byState = new Map<string, CheckState | undefined>();
    for (const check of [
      ...reading.statements.flatMap((statement) => statement.checks),
      ...reading.loose,
    ]) {
      byState.set(check.node.id, check.state);
    }
    const counted = new Map<CheckState | undefined, number>();
    for (const held of byState.values()) counted.set(held, (counted.get(held) ?? 0) + 1);
    return counted;
  }, [reading]);
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-[18px] rounded-[10px] border px-[18px] py-3.5 ${pageLineBorder} ${pagePaperBg}`}
      data-verification-summary=""
    >
      <p className={`text-sm leading-5 font-semibold ${pageInkText}`} data-verification-covered="">
        <span {...authorText}>{covered}</span> <span {...pageChrome}>{VERIFICATION_WORDS.of}</span>{" "}
        <span {...authorText}>{total}</span>{" "}
        <span {...pageChrome}>{VERIFICATION_WORDS.covered}</span>
      </p>
      <span
        aria-hidden="true"
        className={`flex h-3 min-w-[220px] flex-1 overflow-hidden rounded-[6px] ${pageGuideBg}`}
        data-verification-bar=""
      >
        {STATEMENT_STATES.filter((state) => counts[state] > 0).map((state) => (
          <i
            className={`block h-full ${STATEMENT_FILLS[state]}`}
            key={state}
            style={{ width: `${(counts[state] / Math.max(total, 1)) * 100}%` }}
          />
        ))}
      </span>
      <p
        className={`flex min-w-0 flex-wrap gap-[14px] text-sm leading-5 ${pageMutedText}`}
        data-verification-legend=""
      >
        {STATEMENT_STATES.map((state) => (
          <span className="inline-flex items-center gap-[5px]" key={state}>
            <NodeGlyph
              className={`size-3 shrink-0 ${STATEMENT_TONES[state]}`}
              token={GLYPH_TOKENS.statements[state]}
            />
            <span className={pageInkText} {...authorText}>
              {counts[state]}
            </span>{" "}
            <span {...pageChrome}>{VERIFICATION_WORDS.states[state]}</span>
          </span>
        ))}
      </p>
      <p
        className={`flex min-w-0 basis-full flex-wrap gap-x-[14px] gap-y-1 text-xs leading-5 ${pageMutedText}`}
        data-verification-check-legend=""
      >
        {CHECK_STATES.map((state) => (
          <span
            className="inline-flex items-center gap-[5px]"
            data-check-legend-state={state}
            key={state}
          >
            <NodeGlyph
              className={`size-3 shrink-0 ${checkTone(state)}`}
              token={GLYPH_TOKENS.states.check[state]}
            />
            <span className={pageInkText} {...authorText}>
              {inState.get(state) ?? 0}
            </span>{" "}
            <span {...pageChrome}>{NODE_STATE_WORDS.check[state]}</span>
          </span>
        ))}
      </p>
      {commit === undefined ? null : (
        <p className={`min-w-0 text-sm leading-5 ${pageMutedText}`} data-verification-commit="">
          <span {...pageChrome}>{VERIFICATION_WORDS.commit}</span>{" "}
          <code className={`font-mono break-all ${pageInkText}`} {...authorText}>
            {shortCommit(commit)}
          </code>
        </p>
      )}
    </div>
  );
}

/** The chips in their order: All, which is no state (`undefined`), then each state. */
const VERIFICATION_CHIP_ORDER = [undefined, ...STATEMENT_STATES] as const;

/** The chips over the table (the prototype's `.vchips`): All, and one per state a statement can
 *  be in with how many of the issue's stand in it. Pressing one draws those statements alone,
 *  pressing it again or pressing All draws them all, as the filter row's own controls work.
 *  Every chip is a press the keyboard reaches, one whose state holds no statement too, which
 *  draws the page's line for it. */
function Chips({
  counts,
  onlyState,
  onPress,
  total,
}: {
  counts: Readonly<Record<StatementState, number>>;
  onlyState: StatementState | undefined;
  onPress: (state: StatementState | undefined) => void;
  total: number;
}): ReactNode {
  return (
    <div className="my-[14px] flex min-w-0 flex-wrap gap-1.5" data-verification-chips="">
      {VERIFICATION_CHIP_ORDER.map((state) => {
        const selected = state === onlyState;
        const name = state ?? "all";
        return (
          <Chip
            hooks={{ "data-verification-chip": name }}
            key={name}
            onClick={() => onPress(selected ? undefined : state)}
            pageShape="pill"
            selected={selected}
          >
            <span {...pageChrome}>
              {state === undefined ? VERIFICATION_WORDS.all : VERIFICATION_WORDS.states[state]}
            </span>{" "}
            <span className="text-xs font-medium" {...authorText}>
              {state === undefined ? total : counts[state]}
            </span>
          </Chip>
        );
      })}
    </div>
  );
}

/** Whole proof context, with no statement-edit or shaping-decision controls. */
function Statement({
  context,
  onPress,
  onPressChecks,
  presses,
  statement,
  statementNames,
  tabIndexFor,
  shownResults,
  moreResults,
  shownChecks,
  moreChecks,
}: {
  context: boolean;
  onPress: (row: string, pressed: boolean | undefined) => void;
  onPressChecks: (row: HTMLElement) => void;
  presses: ReadonlyMap<string, boolean>;
  statement: DrawnStatement;
  statementNames: ReadonlyMap<string, string>;
  tabIndexFor: (id: string) => 0 | -1;
  shownResults: (check: CheckReading) => number;
  moreResults: (id: string) => void;
  shownChecks: number;
  moreChecks: () => void;
}): ReactNode {
  const node = statement.node;
  const count = node.counts?.checks ?? statement.checks.length;
  const route = node.reference === undefined ? undefined : parseNodeReference(node.reference);
  const block = route !== undefined && "block" in route ? route.block : undefined;
  const spec =
    route !== undefined && "key" in route && block !== undefined
      ? `${presetPath(route.key, "spec")}${blockFragment(block.id)}`
      : undefined;
  return (
    <div
      aria-expanded={statement.checks.length === 0 ? undefined : true}
      aria-level={1}
      className={ROW}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={statement.canonicalKind ?? node.type}
      data-statement-state={statement.state}
      data-verification-card=""
      data-verification-row={node.id}
      role="treeitem"
      tabIndex={tabIndexFor(node.id)}
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions lint/a11y/useKeyWithClickEvents: a pointer's way to the row's Enter action; links keep their own press. */}
      <div
        className={CELL}
        onClick={(event) => {
          if (!pressIsOwn(event)) onPressChecks(event.currentTarget.parentElement as HTMLElement);
        }}
      >
        <div className={`text-[15px] leading-6 break-words ${pageWordsText}`} data-node-words="">
          <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
        </div>
        <Attribution canonicalKind={statement.canonicalKind} node={node} />
        {node.parentLine === undefined ? null : (
          <NodeParentLine line={node.parentLine} spaced tabStops />
        )}
        <p className={`mt-1 text-xs leading-5 ${pageQuietText}`} data-verification-coverage="">
          <span {...authorText}>{count}</span>{" "}
          <span {...pageChrome}>
            {count === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many}
          </span>
          {spec === undefined ? null : (
            <>
              {" · "}
              <Link className="dispatch-inline-link" to={spec} {...pageChrome}>
                {VERIFICATION_WORDS.open_in_spec}
              </Link>
            </>
          )}
        </p>
        <p
          className={`mt-1 flex items-center gap-1.5 text-xs leading-5 ${STATEMENT_TONES[statement.state]}`}
        >
          <NodeGlyph
            className="size-3.5 shrink-0"
            token={GLYPH_TOKENS.statements[statement.state]}
          />
          <span data-statement-state={statement.state} {...pageChrome}>
            {VERIFICATION_WORDS.states[statement.state]}
          </span>
        </p>
        <Gaps node={node} />
      </div>
      {statement.checks.length === 0 ? null : (
        // biome-ignore lint/a11y/useSemanticElements: WAI-ARIA tree children belong to a group.
        <div className={`${CHILD_GROUP} mr-3 mb-3`} role="group">
          {statement.checks.slice(0, shownChecks).map((check) => {
            const row = checkRowId(node.id, check.node.id);
            return (
              <Check
                check={check}
                key={row}
                loose={false}
                onPress={onPress}
                pressed={presses.get(row)}
                row={row}
                statementNames={statementNames}
                tabIndex={tabIndexFor(row)}
                moreResults={() => moreResults(check.node.id)}
                shown={shownResults(check)}
                tabIndexFor={tabIndexFor}
              />
            );
          })}
          {statement.checks.length <= shownChecks ? null : (
            <button
              className={`dispatch-inline-link self-start text-xs leading-5 ${pageQuietText}`}
              data-verification-more-checks=""
              onClick={moreChecks}
              type="button"
              {...pageChrome}
            >
              <span>
                {VERIFICATION_WORDS.next_results}
                {" · "}
                <span {...authorText}>{statement.checks.length - shownChecks}</span>{" "}
                {VERIFICATION_WORDS.results_left}
              </span>
            </button>
          )}
        </div>
      )}
      {statement.elsewhere <= 0 ? null : (
        <p
          className={`${CELL} text-xs leading-5 ${pageQuietText}`}
          data-verification-elsewhere=""
          {...pageChrome}
        >
          <span {...authorText}>{statement.elsewhere.toLocaleString()}</span>{" "}
          {statement.elsewhere === 1
            ? VERIFICATION_WORDS.elsewhere_one
            : VERIFICATION_WORDS.elsewhere_many}
        </p>
      )}
    </div>
  );
}

/** One check placement, its actual standing, and its results as nested rows. A page extent is
 * shared by stored check id; row keys remain distinct under each served statement. */
function Check({
  check,
  loose,
  onPress,
  pressed,
  row,
  statementNames,
  tabIndex,
  shown,
  moreResults,
  tabIndexFor,
}: {
  check: CheckReading;
  loose: boolean;
  onPress: (row: string, pressed: boolean | undefined) => void;
  pressed: boolean | undefined;
  row: string;
  statementNames: ReadonlyMap<string, string>;
  tabIndex: 0 | -1;
  shown: number;
  moreResults: () => void;
  tabIndexFor: (id: string) => 0 | -1;
}): ReactNode {
  const [focusInside, setFocusInside] = useState(false);
  const drawnAtPress = useRef<boolean | undefined>(undefined);
  const node = check.node;
  const opened = pressed ?? focusInside;
  const canonical = check.canonical;
  const level = loose ? 1 : 2;
  const results = check.results.slice(0, shown);
  const remaining = check.results.length - results.length;
  const pointerPress = (event: MouseEvent<HTMLElement>) => {
    const drawn = drawnAtPress.current ?? opened;
    drawnAtPress.current = undefined;
    if (!pressIsOwn(event)) onPress(row, !drawn);
  };
  return (
    <div
      aria-expanded={results.length === 0 ? undefined : true}
      aria-level={level}
      className="flex min-w-0 flex-col"
      data-facts-open={opened}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={check.state}
      data-node-type={node.type}
      data-verification-check=""
      data-verification-loose={loose ? "" : undefined}
      data-verification-row={row}
      onBlur={(event) => {
        if (
          event.relatedTarget instanceof Node &&
          event.currentTarget.contains(event.relatedTarget)
        )
          return;
        setFocusInside(false);
        if (pressed === false) onPress(row, undefined);
      }}
      onFocus={(event) =>
        setFocusInside((event.target as Element).closest(TREE_ROW) === event.currentTarget)
      }
      role="treeitem"
      tabIndex={tabIndex}
    >
      <div className="min-w-0 pb-4">
        {/* biome-ignore lint/a11y/noStaticElementInteractions: whole words hold their own links, so cannot be a nested button. */}
        <div
          className={`min-w-0 text-sm leading-6 break-words ${pageWordsText} ${focusVisibleRing}`}
          data-verification-check-words=""
          onClick={pointerPress}
          onKeyDown={(event: KeyboardEvent<HTMLElement>) => {
            if (
              event.target !== event.currentTarget ||
              event.altKey ||
              event.ctrlKey ||
              event.metaKey
            )
              return;
            if (event.key !== "Enter" && event.key !== " ") return;
            event.preventDefault();
            onPress(row, !opened);
          }}
          onMouseDown={() => {
            drawnAtPress.current = opened;
          }}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: the words retain their keyboard facts action.
          tabIndex={0}
        >
          <div data-node-words="">
            <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
          </div>
        </div>
        <Attribution node={node} />
        {canonical?.childIssue === undefined ? null : (
          <p className={`mt-1 text-xs leading-5 ${pageQuietText}`} data-verification-child-check="">
            <Link
              className="dispatch-inline-link font-semibold"
              to={canonical.childIssue.href}
              {...authorText}
            >
              {canonical.childIssue.issueKey}
            </Link>
          </p>
        )}
        {canonical === undefined ? (
          <AlsoUnder chips={node.alsoUnder} names={statementNames} />
        ) : canonical.otherParents.length === 0 ? null : (
          <p className={`mt-1 text-xs leading-5 ${pageQuietText}`} data-node-parent-line="">
            <span {...pageChrome}>{CONTROL_LABELS.also_under} </span>
            {canonical.otherParents.map((parent, index) => (
              <span key={parent.nodeId} {...authorText}>
                {index === 0 ? "" : ", "}
                {parent.name}
              </span>
            ))}
          </p>
        )}
        {canonical === undefined ? null : <NodeMarks marks={canonical.marks} place="state-line" />}
        <Gaps node={node} />
        {check.state === undefined ? null : (
          <p
            className={`mt-1 flex items-center gap-1.5 text-xs leading-5 ${checkTone(check.state)}`}
          >
            <NodeGlyph
              className="size-3.5 shrink-0"
              token={GLYPH_TOKENS.states.check[check.state]}
            />
            <span data-node-state={check.state} {...pageChrome}>
              {NODE_STATE_WORDS.check[check.state]}
            </span>
          </p>
        )}
        {opened ? (
          <div className="mt-1 min-w-0" data-node-body="">
            <NodeFacts facts={node.facts} tabStops />
          </div>
        ) : null}
      </div>
      {results.length === 0 ? null : (
        // biome-ignore lint/a11y/useSemanticElements: results are the check treeitem's own child rows.
        <div className={CHILD_GROUP} role="group">
          {results.map((result) => (
            <Result
              key={`${row} ${result.id}`}
              level={level + 1}
              opened={opened}
              record={check.records.get(result.id)}
              result={result}
              row={`${row} ${result.id}`}
              stands={check.standsOn === result.id}
              tabIndex={tabIndexFor(`${row} ${result.id}`)}
            />
          ))}
        </div>
      )}
      {remaining <= 0 ? null : (
        <button
          className={`dispatch-inline-link mt-2 self-start text-xs leading-5 ${pageQuietText}`}
          data-verification-earlier=""
          onClick={moreResults}
          type="button"
          {...pageChrome}
        >
          <span>
            {VERIFICATION_WORDS.next_results}
            {" · "}
            <span {...authorText}>{remaining}</span> {VERIFICATION_WORDS.results_left}
          </span>
        </button>
      )}
    </div>
  );
}

/** Each immutable observation is its own third-level tree row, not a latest-result column. */
function Result({
  opened,
  record,
  result,
  stands,
  row,
  tabIndex,
  level,
}: {
  opened: boolean;
  record: CheckResult | undefined;
  result: TreeNode;
  stands: boolean;
  row: string;
  tabIndex: 0 | -1;
  level: number;
}): ReactNode {
  const [focused, setFocused] = useState(false);
  return (
    <div
      aria-level={level}
      className="min-w-0 pb-4"
      data-node-id={result.id}
      data-node-row=""
      data-node-type={result.type}
      data-result-stands={stands ? "" : undefined}
      data-verification-result=""
      data-verification-row={row}
      role="treeitem"
      tabIndex={tabIndex}
      onFocus={() => setFocused(true)}
      onBlur={(event) => {
        if (
          event.relatedTarget instanceof Node &&
          event.currentTarget.contains(event.relatedTarget)
        )
          return;
        setFocused(false);
      }}
    >
      <div className={`text-sm leading-6 break-words ${pageWordsText}`} data-node-words="">
        <RowText markdown={result.text} tabStops tree={result.tree} />
      </div>
      <Attribution node={result} />
      <div
        className={`mt-1 text-xs leading-5 break-words ${pageQuietText}`}
        data-verification-result-context=""
      >
        {record === undefined ? null : (
          <>
            <span {...pageChrome}>
              {record.retracted === undefined
                ? RESULT_VERDICT_WORDS[record.verdict as keyof typeof RESULT_VERDICT_WORDS]
                : NODE_STATE_WORDS.check.retracted}
            </span>
            {record.commit_sha === "" ? null : (
              <>
                {" · "}
                <code {...authorText}>{record.commit_sha}</code>
              </>
            )}
            {(record.not_counted ?? "") === "" ? null : <p {...authorText}>{record.not_counted}</p>}
            {record.retracted === undefined ? null : (
              <p {...authorText}>{record.retracted.reason}</p>
            )}
          </>
        )}
        {stands ? <p {...pageChrome}>{VERIFICATION_WORDS.stands}</p> : null}
      </div>
      {opened || focused ? (
        <div className={RESULT_FACTS} data-node-body="">
          <NodeFacts facts={result.facts} tabStops />
        </div>
      ) : null}
    </div>
  );
}

/** Kind is a neutral word and shape; the author and time stay directly with their own words. A
 *  canonical node's own kind (`canonicalKind`) outranks the legacy tree's type of it. */
function Attribution({
  canonicalKind,
  node,
}: {
  canonicalKind?: OutlineKind;
  node: TreeNode;
}): ReactNode {
  const type = canonicalKind ?? node.type;
  const kind = isOutlineKind(type) ? neutralKindMark(type) : neutralKindMark("block");
  return (
    <p
      className={`mt-0.5 flex flex-wrap items-center gap-x-2 text-xs leading-5 ${pageQuietText}`}
      data-node-attribution=""
    >
      <span
        className={`inline-flex items-center gap-1 ${kind.className}`}
        data-node-kind=""
        {...pageChrome}
      >
        <NodeGlyph className="size-3 shrink-0" token={kind.glyph} />
        {kind.word}
      </span>
      <Author actor={node.author} />
      {node.at === undefined ? null : (
        <span data-node-time="" {...authorText}>
          {shortDay(node.at)}
        </span>
      )}
    </p>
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

/** The other statements a check is drawn under, each named as every chip of the page names a
 *  block (`chipName`): a check serves several statements and this body draws it under each. A
 *  target is named from the statement the view already holds for it (`names`, by its address),
 *  by the line the names store projects from the reading the page published for it - the first
 *  block of its words that holds any, a reference inside it read as its short form, since a name
 *  inside a name resolves nothing - cut to a chip's room. So no mark the author typed is drawn
 *  and a statement whose words open on "1." keeps it. A target the view holds no statement for
 *  and one the store holds no line for draw nothing, a comma stands only between targets that
 *  are drawn, and the line is drawn only where one is. The reading list's `node-row-chip`
 *  (`DISPATCH_READING_SURFACES`) says why a chip's words are drawn so. */
function AlsoUnder({
  chips,
  names,
}: {
  chips: readonly NodeChip[];
  /** Each statement of the issue by its address, named by its first words. */
  names: ReadonlyMap<string, string>;
}): ReactNode {
  const named = chips.flatMap((chip) => {
    const words = names.get(chip.ref) ?? "";
    return words === "" ? [] : [{ ref: chip.ref, words }];
  });
  if (named.length === 0) return null;
  return (
    <p
      className={`mt-0.5 min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}
      data-node-trail=""
    >
      <span {...pageChrome}>{CONTROL_LABELS.also_under} </span>
      {named.map((chip, place) => (
        <span data-node-chip="" key={chip.ref}>
          {place === 0 ? null : <span {...pageChrome}>, </span>}
          <span {...authorText}>{chip.words}</span>
        </span>
      ))}
    </p>
  );
}

/** Each gap the node carries, said in full where the picture draws "No check proves this": a
 *  statement no check serves, and a check whose `serves` names no statement. */
function Gaps({ node }: { node: TreeNode }): ReactNode {
  if (node.gaps.length === 0) return null;
  return (
    <>
      {node.gaps.map((gap) => (
        <p
          className={`mt-1 min-w-0 text-xs leading-[18px] font-semibold ${pageFailedText}`}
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
 *  is lost. It is a row of the tree and of the table, as a check that serves no statement is.
 *  The links in its words are tab stops, as every control of the view is: the tree's keys move
 *  between rows and reach no link inside one. A comment or a message its author corrected
 *  carries its mark as the outline's row does (INFRA-1523, R2 and R3): a deleted one draws the
 *  deleted line in place of its words (`DeletedLine`), from the delete and never from its text,
 *  which names the actor as no registry knows it and the time as stored; an edited one says
 *  ` · edited` after its kind (`EditedMark`), outside its words, as the outline's row says it in
 *  its margin. */
function OtherRow({ node, tabIndex }: { node: TreeNode; tabIndex: 0 | -1 }): ReactNode {
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  return (
    <div
      aria-level={1}
      className={`${CELL} ${ROW}`}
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
}
