import type { TreeNode } from "../issue-tree";
import { type CheckState, NODE_STATE_WORDS } from "../page-words";
import type { CheckReading, VerificationReading } from "./statement-state";

/**
 * The Verification view's index (design part 3.2, the Checks section of the Contents pane and the
 * Outline sheet): one line for each group of the view, in the view's order - each statement it
 * draws, with its checks' counts by state, and last the checks that serve no statement, with
 * their count. It is read from the reading the view draws (`verificationReading` over the tree
 * the Verification filter leaves), so it narrows with the view's filter and counts each check in
 * the state its row draws. Pure: the slot draws it, and the unit rows read it.
 */

/** The group id of the checks that serve no statement (design part 5.3): their index line's,
 *  their heading line's and, once the view draws its groups, their group's. */
export const NO_STATEMENT_GROUP = "no-statement";

/** The seven states a check can be in, in the order the page declares them. */
const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** One line of the Checks index. */
export interface VerificationIndexLine {
  /** How many checks the group holds. */
  readonly checks: number;
  /** The statement whose checks the group holds; undefined for the checks that serve none. */
  readonly node: TreeNode | undefined;
  /** The statement's number (`spec-index.ts`'s `statementNumbers`). */
  readonly number: number | undefined;
  /** How many of the group's checks stand in each state that holds one, in the page's order of
   *  the states. A check whose results the page has not read stands in none. */
  readonly states: readonly { readonly count: number; readonly state: CheckState }[];
}

/** Each state that holds a check of `checks`, with how many do. */
function statesOf(checks: readonly CheckReading[]): VerificationIndexLine["states"] {
  return CHECK_STATES.flatMap((state) => {
    const count = checks.filter((check) => check.state === state).length;
    return count === 0 ? [] : [{ count, state }];
  });
}

/** The Checks index of `reading`, each statement numbered by `numbers`. The checks that serve no
 *  statement stand last, where the view draws any. */
export function verificationIndex(
  reading: VerificationReading,
  numbers: ReadonlyMap<string, number>
): readonly VerificationIndexLine[] {
  const lines: VerificationIndexLine[] = reading.statements.map((statement) => ({
    checks: statement.checks.length,
    node: statement.node,
    number: numbers.get(statement.node.id),
    states: statesOf(statement.checks),
  }));
  if (reading.loose.length > 0) {
    lines.push({
      checks: reading.loose.length,
      node: undefined,
      number: undefined,
      states: statesOf(reading.loose),
    });
  }
  return lines;
}
