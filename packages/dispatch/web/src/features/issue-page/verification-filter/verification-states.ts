import { pageStateText } from "../../../theme/classes";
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
const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** A state of the Verification view's Filter menu: a check's or a statement's. Their tokens are
 *  the page's own, and no check's token is a statement's. */
export type VerificationState = CheckState | StatementState;

/** Every state of the menu, a check's first, in the order the menu draws them. */
export const VERIFICATION_STATES: readonly VerificationState[] = [
  ...CHECK_STATES,
  ...STATEMENT_STATES,
];

function isCheckState(state: VerificationState): state is CheckState {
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
 *  that serve none. The view's header counts them as the issue's own (design part 5.3). */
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
 * statements, as the chips' All counted them; a check's seven states, each with how many of the
 * issue's checks stand in it, counted once each, out of all of them; then a statement's three,
 * with how many of its statements stand in each, out of all of them. Each state carries its shape
 * and its colour. Undefined `issue`, while the view's reads are out, offers every state with no
 * count.
 */
export function verificationFilter(issue: VerificationReading | undefined): ViewFilter {
  const checks = issue === undefined ? undefined : eachCheckOnce(issue);
  const counts = issue === undefined ? undefined : statementCounts(issue.statements);
  return {
    all: issue?.statements.length,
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

/** `reading` as `on` leaves it (`narrowedStatements`, `narrowedChecks`), with no other row: a
 *  state leaves out a node an address named beside the view's rows, as the chips did, and the
 *  stage then draws the outline at it in the view's place (`slots/stage.tsx`). */
export function narrowedReading(
  reading: VerificationReading,
  on: VerificationState | undefined
): VerificationReading {
  if (on === undefined) return reading;
  return {
    ...reading,
    loose: narrowedChecks(reading.loose, on),
    others: [],
    statements: narrowedStatements(reading.statements, on),
  };
}
