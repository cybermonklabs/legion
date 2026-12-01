import type { TreeNode } from "../issue-tree";
import type { CheckReading, StatementReading } from "./statement-state";
import { NO_STATEMENT_GROUP } from "./verification-index";

/**
 * The Verification view's groups as the page draws them (design part 5.3): one for each
 * statement, in the spec's order, and last the checks that serve no statement; each drawn a page
 * of 50 checks at a time, with the rest behind the control that says how many are left (root
 * R40); and each check drawn whole in one place only. A check serves several statements and the
 * tree holds it under each: it is drawn whole under the first of its statements whose group
 * draws it - after the Filter's state and the pages - and under each other statement that draws
 * it as one line that names where it stands whole. Pure: the body draws it, and the unit rows read
 * it.
 */

/** How many checks a group draws at first, and how many more each press of its control draws. */
export const GROUP_PAGE = 50;

/** One check a group draws: whole, or as the one line that names the statement it stands whole
 *  under (`drawnUnder`). */
export interface GroupEntry {
  readonly check: CheckReading;
  /** The statement the check is drawn whole under, where this group draws it as one line; absent
   *  where this group draws it whole. */
  readonly drawnUnder?: TreeNode;
}

/** One group of the view, as the page draws it now. */
export interface DrawnGroup<S extends StatementReading> {
  /** The group's id: its statement's node id, or `NO_STATEMENT_GROUP`. */
  readonly id: string;
  /** The statement whose checks it holds; absent for the checks that serve no statement. */
  readonly statement: S | undefined;
  /** The checks it draws, in its order: its first pages. */
  readonly entries: readonly GroupEntry[];
  /** How many of its checks stand behind its control, none drawn yet. */
  readonly left: number;
}

/**
 * The groups of `statements` and of `loose`, the checks that serve none, each drawing as many of
 * its checks as `pages` holds for it (by its id; `GROUP_PAGE` where it holds none), and at least
 * every check up to the last one the address names (`named`), in whole pages, so an address that
 * names a check draws it. A statement is a group whether it holds a check or not; the checks that
 * serve none are a group where there is one.
 */
export function drawnGroups<S extends StatementReading>({
  loose,
  named,
  pages,
  statements,
}: {
  loose: readonly CheckReading[];
  named: ReadonlySet<string>;
  pages: ReadonlyMap<string, number>;
  statements: readonly S[];
}): readonly DrawnGroup<S>[] {
  // The statement each check is drawn whole under, by the check's node id, as the groups are met.
  const whole = new Map<string, TreeNode>();
  const group = (
    id: string,
    statement: S | undefined,
    checks: readonly CheckReading[]
  ): DrawnGroup<S> => {
    const drawn = checks.slice(0, pageOf(id, checks, pages, named));
    const entries = drawn.map((check): GroupEntry => {
      const under = whole.get(check.node.id);
      if (under !== undefined) return { check, drawnUnder: under };
      if (statement !== undefined) whole.set(check.node.id, statement.node);
      return { check };
    });
    return { entries, id, left: checks.length - drawn.length, statement };
  };
  const groups = statements.map((statement) =>
    group(statement.node.id, statement, statement.checks)
  );
  return loose.length === 0 ? groups : [...groups, group(NO_STATEMENT_GROUP, undefined, loose)];
}

/** How many of `checks` group `id` draws: its pages so far, and every check up to the last one
 *  `named` names, in whole pages. */
function pageOf(
  id: string,
  checks: readonly CheckReading[],
  pages: ReadonlyMap<string, number>,
  named: ReadonlySet<string>
): number {
  const held = pages.get(id) ?? GROUP_PAGE;
  if (named.size === 0) return held;
  let last = -1;
  for (const [at, check] of checks.entries()) {
    if (named.has(check.node.id)) last = at;
  }
  return last < held ? held : Math.ceil((last + 1) / GROUP_PAGE) * GROUP_PAGE;
}
