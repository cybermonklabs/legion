import { pageStateText } from "../../../theme/classes";
import type { TreeNode } from "../issue-tree";
import {
  type CheckState,
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  type StatementState,
  VERIFICATION_WORDS,
} from "../page-words";
import type { ViewFilter } from "../view-row-tools";
import {
  type CheckReading,
  STATEMENT_STATES,
  type StatementReading,
  statementCounts,
  type VerificationReading,
} from "./statement-state";

/**
 * The Verification view's states in the view row's Filter menu (design parts 5 and 5.3): the seven
 * states a check can be in and the three a statement can be in, each with how many of the issue's
 * checks or statements stand in it, and what each leaves of the view. They are the chips' filter
 * the body drew over its table, by a statement's state, with a check's states beside them, and
 * `?state=` holds the one on (`view-row-tools.tsx`). Pure: the body, the Checks index and the unit
 * rows read the same rules.
 */

/** The seven states a check can be in, in the order the page declares them. */
export const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** A state of the Verification view's Filter menu: a check's or a statement's. Their tokens are
 *  the page's own, and no check's token is a statement's. */
export type VerificationState = CheckState | StatementState;

/** Every state of the menu, a check's first, in the order the menu draws them. */
export const VERIFICATION_STATES: readonly VerificationState[] = [
  ...CHECK_STATES,
  ...STATEMENT_STATES,
];

/** Whether `state` is a check's, not a statement's. */
export function isCheckState(state: VerificationState): state is CheckState {
  return state in NODE_STATE_WORDS.check;
}

/** The colour each state of a statement is drawn in, which repeats what its word and its shape
 *  already say: met in the passed green, not met in the failed red, unknown quiet. */
export const STATEMENT_TONES: Readonly<Record<StatementState, string>> = {
  met: pageStateText.passed,
  not_met: pageStateText.failed,
  unknown: pageStateText.quiet,
};

/** How a check's state is coloured: the passed green and the failed red the page already draws
 *  a check in, and the quiet grey for the five that are neither. */
export function checkTone(state: CheckState): string {
  if (state === "passed") return pageStateText.passed;
  return state === "failed" ? pageStateText.failed : pageStateText.quiet;
}

/** The issue's checks, each once however many statements it serves: the statements' and those
 *  that serve none. The view's header counts them as the issue's own (design part 5.3), and the
 *  Filter menu's "All" is their count (`verificationFilter`). */
export function eachCheckOnce(issue: VerificationReading): readonly CheckReading[] {
  const byId = new Map<string, CheckReading>();
  for (const check of [
    ...issue.statements.flatMap((statement) => statement.checks),
    ...issue.loose,
  ]) {
    if (!byId.has(check.node.id)) byId.set(check.node.id, check);
  }
  return [...byId.values()];
}

/**
 * What the Verification view hands its Filter control (`ViewFilter`), read from `issue`, the
 * issue's reading with no words query, so a query never changes a count: "All" with the issue's
 * checks, each once (`eachCheckOnce`), the number the view's header says, "50 checks"; a check's
 * seven states, each with how many of the issue's checks stand in it, counted once each, out of
 * all of them; then a statement's three, with how many of its statements stand in each, out of
 * all of them. Each state keeps the count of its own group, a check's states checks and a
 * statement's statements, as "All" counts what the view draws with no state on. Each state
 * carries its shape and its colour. Undefined `issue`, while the view's reads are out, offers
 * every state with no count.
 */
export function verificationFilter(issue: VerificationReading | undefined): ViewFilter {
  const checks = issue === undefined ? undefined : eachCheckOnce(issue);
  const counts = issue === undefined ? undefined : statementCounts(issue.statements);
  return {
    all: checks?.length,
    groups: [
      {
        heading: VERIFICATION_WORDS.checks,
        states: CHECK_STATES.map((state) => ({
          count: checks?.filter((check) => check.state === state).length,
          glyph: { token: GLYPH_TOKENS.states.check[state], tone: checkTone(state) },
          token: state,
          word: NODE_STATE_WORDS.check[state],
        })),
        total: checks?.length,
        unit: { many: VERIFICATION_WORDS.check_many, one: VERIFICATION_WORDS.check_one },
      },
      {
        heading: CONTROL_LABELS.index_spec,
        states: STATEMENT_STATES.map((state) => ({
          count: counts?.[state],
          glyph: { token: GLYPH_TOKENS.statements[state], tone: STATEMENT_TONES[state] },
          token: state,
          word: VERIFICATION_WORDS.states[state],
        })),
        total: issue?.statements.length,
        unit: { many: CONTENTS_MARK_WORDS.statements, one: NODE_TYPE_NAMES.requirement },
      },
    ],
  };
}

/** The statements `on` leaves, each with the checks it leaves of it: under a check's state, each
 *  statement that holds a check in that state, with those checks alone; under a statement's state,
 *  each statement in it, with all its checks; under none, every one as it is. */
export function narrowedStatements<S extends StatementReading>(
  statements: readonly S[],
  on: VerificationState | undefined
): readonly S[] {
  if (on === undefined) return statements;
  if (!isCheckState(on)) return statements.filter((statement) => statement.state === on);
  return statements.flatMap((statement) => {
    const checks = statement.checks.filter((check) => check.state === on);
    return checks.length === 0 ? [] : [{ ...statement, checks }];
  });
}

/** The checks that serve no statement that `on` leaves: those in a check's state where it is one,
 *  none under a statement's state, every one under none. */
export function narrowedChecks(
  checks: readonly CheckReading[],
  on: VerificationState | undefined
): readonly CheckReading[] {
  if (on === undefined) return checks;
  return isCheckState(on) ? checks.filter((check) => check.state === on) : [];
}

/** What one part of the body draws of its checks, a statement's or the checks' that serve none
 *  (`keptChecks`). */
interface DrawnChecks {
  /** Each check drawn, as the issue's reading of it says it stands, in the order that reading
   *  holds them: the part's own checks and each check a result the query kept alone is drawn
   *  with. */
  readonly checks: readonly CheckReading[];
  /** Each check among `checks` the query kept an earlier result of, by its node's id, with the
   *  ids of those results: the check draws them under its latest result, and no other earlier
   *  one, with its line of earlier results shut, so the view draws no result the reader neither
   *  kept by the query nor opened. */
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  /** The ids of the results the query kept alone that are drawn with their check in `checks`,
   *  and so as no row of their own. */
  readonly lifted: ReadonlySet<string>;
}

/** A statement as the body draws it: the query's reading of it, with the state the issue's
 *  reading gives it, the count of its child issues' checks, and its checks as `keptChecks` draws
 *  them. */
export interface DrawnStatement extends StatementReading {
  /** Each of its checks the query kept an earlier result of, with those results
   *  (`DrawnChecks.kept`). */
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  /** How many checks the coverage read counts for the statement beyond every one the view with
   *  no query holds under it, those behind its group's control included, which serve it from an
   *  issue under this one. At 0 or less the statement draws no line for them. */
  readonly elsewhere: number;
}

/**
 * Each statement of the query's reading (`read`), as the issue's reading (`issue`, the view with
 * no query) says it stands, so a query that leaves out a statement's own check never changes its
 * state, with its checks as `keptChecks` draws them. Its count of child issues' checks is the
 * checks the coverage read counts for it less the distinct checks the issue's reading holds under
 * it, so a query never counts this issue's own checks as a child's. A statement the issue's
 * reading does not hold is read from the query's reading alone. With no query typed (`queried`
 * false) the two readings are one, which keeps no result: every result is a child of its check
 * there, and counted as kept each would be drawn.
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

/** The rows the body draws of its own after its statements (`drawnTable`). */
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
 * The rows the body draws after its statements: each check that serves no statement, and each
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

/** What the Verification view draws of its readings, as its body draws it and its Checks index
 *  counts it (`drawnReading`). */
export interface DrawnReading extends VerificationReading {
  /** Each check that serves no statement the view draws, as `on` leaves them. */
  readonly loose: readonly CheckReading[];
  /** Each of those checks the query kept an earlier result of, with those results
   *  (`DrawnChecks.kept`). */
  readonly looseKept: ReadonlyMap<string, ReadonlySet<string>>;
  /** Each other row the view draws (`DrawnTable.others`): none while a state is on, which leaves
   *  out a node an address named beside the view's rows, as the chips did, and the stage then
   *  draws the outline at it in the view's place (`slots/stage.tsx`). */
  readonly others: readonly TreeNode[];
  /** Each statement the view draws (`drawnStatements`), as `on` leaves it. */
  readonly statements: readonly DrawnStatement[];
}

/** What a state leaves of the other rows: one empty list for every reading. */
const NO_ROWS: readonly never[] = [];

/**
 * What the Verification view draws, the one reading its body draws its groups from and its
 * Checks index counts (design part 3.2): the query's reading (`read`) as the issue's (`issue`,
 * the view with no query) says each statement stands, with its checks as the body draws them
 * (`drawnStatements`, `drawnTable`), each narrowed by the state the Filter menu has on (`on`,
 * `narrowedStatements`, `narrowedChecks`). So the index lists exactly the statements the body
 * draws, with the counts its group headings say. With no query typed (`queried` false) the two
 * readings are one.
 */
export function drawnReading(
  read: VerificationReading,
  issue: VerificationReading,
  queried: boolean,
  on: VerificationState | undefined
): DrawnReading {
  const table = drawnTable(read, issue, queried);
  return {
    ...issue,
    loose: narrowedChecks(table.loose, on),
    looseKept: table.kept,
    others: on === undefined ? table.others : NO_ROWS,
    statements: narrowedStatements(drawnStatements(read, issue, queried), on),
  };
}

/** The `kept` of a part of the body drawn with no query, which keeps no result. */
const NO_KEPT_CHECKS: ReadonlyMap<string, ReadonlySet<string>> = new Map();

/**
 * The checks one part of the body draws under a query, a statement's or the checks' that serve
 * none, in the order the issue's reading holds them in that part (`held`), each that reading of it
 * with the results the query kept of it: the part's own checks in the query's reading (`own`),
 * and each check whose result the query kept where it did not keep the check (from `rows`, the
 * rows the query's reading holds in that part). So every check drawn reads as it does with no
 * query, its state, its latest result and its count of earlier results alike, and stands where
 * it stands with no query, and matching more of a check never draws less of it. A check of the
 * query's own that the issue's reading does not hold is drawn after those, as the query's reading
 * has it.
 *
 * A query that matches a check's words keeps of its results those whose words it matches too,
 * and the query's reading takes the check's latest and earlier results from those alone
 * (`statement-state.ts`), so it can hold no latest and a short count; the results it does hold,
 * but the latest the issue's reading draws anyway, are the ones the query kept. A query that
 * matches a result's words and not its check's keeps the result and lifts it to where the check
 * stood, with the check as its parent line (`presets.ts`), where the query's reading draws no
 * check for it. That result is drawn with its check instead, read from the issue's reading, once
 * and as a row like any other (`lifted`). Where a result the query kept is not the check's
 * latest, the check draws it under its latest and leaves its other earlier results folded behind
 * their line (`kept`): a query that keeps one of a check's 26 results draws that one, not the 25
 * others.
 */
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
