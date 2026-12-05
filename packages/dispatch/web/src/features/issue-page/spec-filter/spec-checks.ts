import { isCheck, isStatement, type TreeNode } from "../issue-tree";
import { SPEC_WORDS, VERIFICATION_WORDS } from "../page-words";

/**
 * What a statement's checks' link in the Spec view counts (dispatch://INFRA-6968's design part
 * 5.2): both sets the coverage read's count holds, and the checks that failed, as "18 checks (17
 * in child issues) · 1 failed". Pure: the body draws it on the statement's first line and in its
 * heading line, and the unit rows read it.
 *
 * - **All** is the coverage read's count (`TreeNode.counts.checks`, `tree-drafts.ts`'s
 *   `addRequirements`), which counts every check that serves the statement, its child issues'
 *   included (`coverage.go`).
 * - **In child issues** is that count less the issue's own checks that serve the statement: the
 *   checks of its Verification document, which the whole tree places under each statement they
 *   serve (`isCheck`). No read of this build names the child that holds one, so the count names
 *   none.
 * - **Failed** counts the checks whose results the page reads, the issue's own on this build,
 *   that stand failed (`TreeNode.state`, `statement-rules.ts`'s `checkStanding`, which the tree's
 *   check node holds).
 */

/** The counts of one statement's checks. */
export interface StatementChecks {
  /** Every check that serves it, as the coverage read counts them. */
  readonly all: number;
  /** How many of them its child issues hold: `all` less the issue's own. */
  readonly children: number;
  /** How many of the issue's own that serve it stand failed. */
  readonly failed: number;
}

/** The counts of each statement's checks in `root`, the whole tree, by the statement's node id,
 *  read at its first placement. */
export function statementChecks(root: TreeNode): ReadonlyMap<string, StatementChecks> {
  const counted = new Map<string, StatementChecks>();
  const walk = (node: TreeNode): void => {
    if (isStatement(node) && !counted.has(node.id)) {
      const own = node.children.filter(isCheck);
      const all = node.counts?.checks ?? 0;
      counted.set(node.id, {
        all,
        children: Math.max(0, all - own.length),
        failed: own.filter((check) => check.state === "failed").length,
      });
    }
    for (const child of node.children) walk(child);
  };
  walk(root);
  return counted;
}

/** One part of the link's words: a count, or the page's own words around it, by a key of its
 *  own among the parts. */
export interface ChecksPart {
  readonly count: boolean;
  readonly key: string;
  readonly words: string;
}

/**
 * The words of a statement's checks' link, in order: every check and its noun, then the checks
 * its child issues hold where it has any, then those that failed where any did ("143 checks (83
 * in child issues) · 1 failed"). Until the reads each statement's checks stand by are held
 * (`counted` false) the link counts all of them alone, since the issue's own and their states
 * are not read yet.
 */
export function checksWords(checks: StatementChecks, counted: boolean): readonly ChecksPart[] {
  const parts: ChecksPart[] = [
    { count: true, key: "all", words: String(checks.all) },
    {
      count: false,
      key: "noun",
      words: ` ${checks.all === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many}`,
    },
  ];
  if (!counted) return parts;
  if (checks.children > 0) {
    parts.push(
      { count: false, key: "children-open", words: " (" },
      { count: true, key: "children", words: String(checks.children) },
      { count: false, key: "children-noun", words: ` ${SPEC_WORDS.in_child_issues})` }
    );
  }
  if (checks.failed > 0) {
    parts.push(
      { count: false, key: "failed-dot", words: " · " },
      { count: true, key: "failed", words: String(checks.failed) },
      { count: false, key: "failed-word", words: ` ${SPEC_WORDS.failed}` }
    );
  }
  return parts;
}
