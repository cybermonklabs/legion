/** The scan's gate, as pure functions over what axe answered and what a worker scanned, so
 *  `e2e/__tests__/accessibility-gate.test.ts` holds it to a real axe result without a browser
 *  (R1 of dispatch://INFRA-7681/spec#b-tags-impacts). `e2e/accessibility.e2e.ts` calls both:
 *  `judgeAxe` after each scan, `staleExclusions` in its `afterAll`.
 *
 *  It imports no module but the exclusions' type, so a bun unit test reads it as it stands. */
import type { AccessibilityExclusion } from "./accessibility-exclusions";

/** The four impacts axe reports, worst first. */
export type Impact = "critical" | "serious" | "moderate" | "minor";

const IMPACTS: readonly Impact[] = ["critical", "serious", "moderate", "minor"];

/** The name a route state's key and an exclusion's key give the settled page, which no state of
 *  an entry may take (`e2e/__tests__/review-routes.test.ts`). */
export const SETTLED = "settled";

/** The part of one node of an axe violation the gate reads. */
export interface AxeNode {
  readonly impact?: string | null;
  /** One selector per frame, outermost first; a shadow root's path is a list of its own. */
  readonly target: readonly (string | readonly string[])[];
}

/** The part of one violated rule of an axe result the gate reads. */
export interface AxeViolation {
  readonly id: string;
  readonly impact?: string | null;
  readonly nodes: readonly AxeNode[];
}

/** The part of an axe result the gate reads: its violations. Its `incomplete` list, the checks
 *  axe could not decide, is no violation, and the gate reads none of it. */
export interface AxeResult {
  readonly violations: readonly AxeViolation[];
}

/** What the gate makes of one scan. */
export interface AxeJudgement {
  /** The violation nodes by impact, counted by node and not by rule, an accepted node among
   *  them: a rule that fires in twelve places is twelve things to fix. A node to which axe gives
   *  no impact is in none of the four. */
  readonly counts: Readonly<Record<Impact, number>>;
  /** The nodes an exclusion accepted. */
  readonly accepted: number;
  /** Each node no exclusion accepted, named by its rule, its impact (`(no impact)` where axe
   *  gives it none), its route state and its selector. */
  readonly failures: readonly string[];
  /** The key (`exclusionKey`) of each exclusion that accepted a node. */
  readonly matchedKeys: readonly string[];
}

/** The route state an exclusion covers, as `scannedRouteStates` keys it: `<entry>` for the
 *  settled page, `<entry>/<state>` for a state. */
export function exclusionRouteState(exclusion: AccessibilityExclusion): string {
  return exclusion.state === undefined ? exclusion.route : `${exclusion.route}/${exclusion.state}`;
}

/** The key a finding and an exclusion meet on, `rule route state selector`, the settled page's
 *  state spelt `settled`. One spelling, because the stale check reads the joined string as the
 *  entry's identity and a node that matched must have written that same string. */
export function exclusionKey(exclusion: AccessibilityExclusion): string {
  return `${exclusion.rule} ${exclusion.route} ${exclusion.state ?? SETTLED} ${exclusion.selector}`;
}

/** `value` as one of the four impacts, or undefined where it is none of them. */
function impactOf(value: string | null | undefined): Impact | undefined {
  return IMPACTS.find((impact) => impact === value);
}

/** Judges one scan of the route state `routeStateKey` (`<entry>` or `<entry>/<state>`): every
 *  node of every impact fails unless an exclusion of the same rule, route, state and selector
 *  accepts it. A node's impact is its own where axe gives it one, else its rule's; a node with
 *  neither fails as `(no impact)` and counts in none of the four. */
export function judgeAxe(
  results: AxeResult,
  routeStateKey: string,
  exclusions: readonly AccessibilityExclusion[]
): AxeJudgement {
  const [route = routeStateKey, state = SETTLED] = routeStateKey.split("/");
  const excluded = new Set(exclusions.map(exclusionKey));
  const counts: Record<Impact, number> = { critical: 0, minor: 0, moderate: 0, serious: 0 };
  const failures: string[] = [];
  const matched = new Set<string>();
  let accepted = 0;
  for (const violation of results.violations) {
    for (const node of violation.nodes) {
      const impact = impactOf(node.impact) ?? impactOf(violation.impact);
      if (impact !== undefined) counts[impact] += 1;
      // `target` is one selector per frame, outermost first; the dashboard's pages hold no
      // frame, so this is one selector in practice and a nested one reads as its path.
      const selector = node.target
        .map((part) => (typeof part === "string" ? part : part.join(" ")))
        .join(" ");
      const key = `${violation.id} ${route} ${state} ${selector}`;
      if (excluded.has(key)) {
        accepted += 1;
        matched.add(key);
      } else {
        const named = impact === undefined ? "(no impact)" : `(${impact})`;
        failures.push(`${violation.id} ${named} on ${routeStateKey} at ${selector}`);
      }
    }
  }
  return { accepted, counts, failures, matchedKeys: [...matched] };
}

/** The exclusions that are stale in what one worker scanned: each whose exact route state
 *  (`exclusionRouteState`) is among `scannedRouteStateKeys` and whose key is not among
 *  `matchedKeys`. An entry whose route state this worker did not scan is not judged, so a row on
 *  another shard or worker never makes an entry look stale, and an entry for one state never
 *  excuses another. */
export function staleExclusions(
  exclusions: readonly AccessibilityExclusion[],
  scannedRouteStateKeys: ReadonlySet<string>,
  matchedKeys: ReadonlySet<string>
): readonly AccessibilityExclusion[] {
  return exclusions.filter(
    (exclusion) =>
      scannedRouteStateKeys.has(exclusionRouteState(exclusion)) &&
      !matchedKeys.has(exclusionKey(exclusion))
  );
}
