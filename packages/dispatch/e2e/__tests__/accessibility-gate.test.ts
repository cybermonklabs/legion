import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import type { AccessibilityExclusion } from "../accessibility-exclusions";
import {
  type AxeResult,
  type AxeViolation,
  exclusionKey,
  type Impact,
  judgeAxe,
  staleExclusions,
} from "../accessibility-gate";

// R1 of dispatch://INFRA-7681/spec#b-tags-impacts: the scan fails on a violation of any impact
// and on a node to which axe gives no impact, an exclusion is the only way to accept one, and an
// exclusion whose route state a worker scanned and that matched nothing there is stale. Every row
// reads the real axe result of the light scan of `issue-artifact` (the fixture's README says how
// it was captured), varied here, never a result written by hand.

/** The kind of result `@axe-core/playwright`'s `analyze()` answers, with the lists the gate does
 *  not read beside its violations. */
interface CapturedAxe extends AxeResult {
  readonly incomplete: readonly AxeViolation[];
  readonly toolOptions: { readonly runOnly: { readonly values: readonly string[] } };
}

const captured: CapturedAxe = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL("./fixtures/accessibility-evidence/axe-issue-artifact-light.json", import.meta.url)
    ),
    "utf8"
  )
);

/** The first of `items`, which the capture must hold. */
function first<Item>(items: readonly Item[], what: string): Item {
  const [item] = items;
  if (item === undefined) throw new Error(`the captured axe result holds no ${what}`);
  return item;
}

/** The captured rule, and its first node's selector, which the rows vary and match on. */
const rule = first(captured.violations, "violation");
const firstSelector = first(rule.nodes, "node").target.join(" ");

/** The route state the capture is of, as `scannedRouteStates` keys a settled page. */
const ROUTE = "issue-artifact";

/** The captured result with its one rule's impact set to `ruleImpact` and its first node's to
 *  `nodeImpact`, each unset where it is `undefined`, as axe leaves an impact it cannot judge. */
function varied(nodeImpact: string | undefined, ruleImpact: string | undefined): AxeResult {
  const nodes = rule.nodes.map((node, index) =>
    index === 0 ? { ...node, impact: nodeImpact } : node
  );
  return { violations: [{ ...rule, impact: ruleImpact, nodes }] };
}

/** An exclusion of the captured rule's first node, on `route` and `state`. */
function entryFor(route: string, state?: string): AccessibilityExclusion {
  return {
    conflictsWith: { assertion: "toBeVisible()", file: "e2e/artifacts.e2e.ts", title: "a row" },
    owner: "dispatch://INFRA-7102",
    reason: "Planted by the gate's own test.",
    route,
    rule: rule.id,
    selector: firstSelector,
    ...(state === undefined ? {} : { state }),
  };
}

describe("the scan's gate", () => {
  // What decides the rows' scope: the capture is the one the README names, with its two serious
  // nodes of one rule and its undecided rule, so a fixture swapped for an empty one fails here
  // and not as rows that pass on nothing.
  test("reads the captured result of the five tags", () => {
    expect(captured.toolOptions.runOnly.values).toEqual([
      "wcag2a",
      "wcag2aa",
      "wcag21a",
      "wcag21aa",
      "wcag22aa",
    ]);
    expect(captured.violations.map((violation) => [violation.id, violation.nodes.length])).toEqual([
      ["target-size", 2],
    ]);
    expect(captured.incomplete.map((check) => check.id)).toEqual(["label-content-name-mismatch"]);
  });

  test.each(["critical", "serious", "moderate", "minor"] as const)(
    "a node of impact %s fails, and counts at its impact",
    (impact: Impact) => {
      const judged = judgeAxe(varied(impact, "serious"), ROUTE, []);
      expect(judged.failures).toContain(`${rule.id} (${impact}) on ${ROUTE} at ${firstSelector}`);
      expect(judged.failures).toHaveLength(2);
      expect(judged.counts[impact]).toBe(impact === "serious" ? 2 : 1);
    }
  );

  test("a node to which axe gives no impact fails as (no impact), in none of the four counts", () => {
    const judged = judgeAxe(varied(undefined, undefined), ROUTE, []);
    expect(judged.failures).toContain(`${rule.id} (no impact) on ${ROUTE} at ${firstSelector}`);
    expect(judged.failures).toHaveLength(2);
    expect(judged.counts).toEqual({ critical: 0, minor: 0, moderate: 0, serious: 1 });
  });

  test("a node with no impact of its own counts at its rule's", () => {
    const judged = judgeAxe(varied(undefined, "moderate"), ROUTE, []);
    expect(judged.failures).toContain(`${rule.id} (moderate) on ${ROUTE} at ${firstSelector}`);
    expect(judged.counts).toEqual({ critical: 0, minor: 0, moderate: 1, serious: 1 });
  });

  test("axe's incomplete list neither counts nor fails", () => {
    const undecided = { ...captured, violations: [] };
    expect(undecided.incomplete).not.toHaveLength(0);
    expect(judgeAxe(undecided, ROUTE, [])).toEqual({
      accepted: 0,
      counts: { critical: 0, minor: 0, moderate: 0, serious: 0 },
      failures: [],
      matchedKeys: [],
    });
  });

  test("an entry of the same rule, route, state and selector accepts the node", () => {
    const entry = entryFor(ROUTE);
    const judged = judgeAxe(captured, ROUTE, [entry]);
    expect(judged.accepted).toBe(1);
    expect(judged.matchedKeys).toEqual([exclusionKey(entry)]);
    expect(judged.failures).toHaveLength(1);
    expect(judged.failures.join("\n")).not.toContain(firstSelector);
    expect(judged.counts.serious).toBe(2);

    const inState = entryFor(ROUTE, "reference-card-open");
    const judgedInState = judgeAxe(captured, `${ROUTE}/reference-card-open`, [inState]);
    expect(judgedInState.accepted).toBe(1);
    expect(judgedInState.matchedKeys).toEqual([exclusionKey(inState)]);
  });

  test("an entry of the same route and another state accepts nothing", () => {
    const entry = entryFor(ROUTE, "comparison-open");
    for (const routeState of [ROUTE, `${ROUTE}/reference-card-open`]) {
      const judged = judgeAxe(captured, routeState, [entry]);
      expect(judged.accepted).toBe(0);
      expect(judged.matchedKeys).toEqual([]);
      expect(judged.failures).toHaveLength(2);
    }
  });

  test("counts by node: the captured rule with two nodes counts two", () => {
    const judged = judgeAxe(captured, ROUTE, []);
    expect(judged.counts).toEqual({ critical: 0, minor: 0, moderate: 0, serious: 2 });
    expect(judged.failures).toHaveLength(2);
  });
});

describe("the stale check", () => {
  // Each row asks for exactly one entry back, so a check that returns nothing fails every row,
  // and one that judges every entry returns the others too.
  const settled = entryFor(ROUTE);
  const inState = entryFor(ROUTE, "comparison-open");
  const elsewhere = entryFor("project-document");

  test("an entry scanned and unmatched is stale", () => {
    const stale = staleExclusions(
      [settled, elsewhere],
      new Set([ROUTE, `${ROUTE}/comparison-open`]),
      new Set()
    );
    expect(stale.map(exclusionKey)).toEqual([exclusionKey(settled)]);
  });

  test("an entry that matched is not stale", () => {
    const stale = staleExclusions(
      [settled, inState],
      new Set([ROUTE, `${ROUTE}/comparison-open`]),
      new Set([exclusionKey(settled)])
    );
    expect(stale.map(exclusionKey)).toEqual([exclusionKey(inState)]);
  });

  test("an entry whose state this worker did not scan is not judged", () => {
    // Another state of the same entry scanned, and the settled page only: neither judges the
    // entry for `comparison-open`, while the settled page's entry is.
    const anotherState = staleExclusions(
      [inState, settled],
      new Set([ROUTE, `${ROUTE}/reference-card-open`]),
      new Set()
    );
    expect(anotherState.map(exclusionKey)).toEqual([exclusionKey(settled)]);
  });

  test("an entry for the settled page is stale when only the settled page was scanned", () => {
    const stale = staleExclusions([settled, inState], new Set([ROUTE]), new Set());
    expect(stale.map(exclusionKey)).toEqual([exclusionKey(settled)]);
  });
});
