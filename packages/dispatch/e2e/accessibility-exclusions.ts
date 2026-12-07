/** The axe findings `e2e/accessibility.e2e.ts` accepts, one entry each, under the scan's rule
 *  (`e2e/accessibility-gate.ts`).
 *
 *  A violation the gate lets through is an entry here, never a disabled rule or a quiet filter:
 *  the gate fails on a finding of any impact that no entry covers, a node to which axe gives no
 *  impact included, and it also fails on an entry whose route state it scanned and that matched
 *  nothing there, so a stale entry cannot hide a regression.
 *
 *  An entry accepts a finding of any impact, and only where the fix would change what another
 *  row of the suite claims - where the accessible page and the behaviour the product was asked
 *  for disagree. That row is the entry's `conflictsWith`: its e2e file, its test title, and a
 *  literal of the assertion in that test that the fix would break. Whoever asks for an entry runs
 *  that test with the proposed fix applied in a throwaway copy and puts the command and the
 *  failure line at that assertion in the request. An entry is written only after the architect of
 *  the issue that added this gate agrees in a comment, which the entry's `reason` links as
 *  `e2e/__tests__/review-routes.test.ts` requires, and its owner is the issue that tracks the
 *  remaining fixes, or a child of it. Every other finding is fixed in `web/src`, in the change that
 *  found it.
 *
 *  After this gate merges, an entry is only taken away and `ACCESSIBILITY_EXCLUSIONS_CEILING`
 *  only goes down, and the owning issue brings the count to 0 before it closes: no pull request
 *  adds an entry or raises the ceiling. `e2e/__tests__/review-routes.test.ts` holds the count to
 *  the ceiling within one revision; a pull request that adds an entry shows the entry and the
 *  ceiling in its diff, and its review refuses it. */
export interface AccessibilityExclusion {
  /** The axe rule id, for example "list". */
  readonly rule: string;
  /** The entry of `e2e/review-routes.ts` this covers, by its `name`. */
  readonly route: string;
  /** The entry's review state this covers, by its `name`; absent, the settled page. */
  readonly state?: string;
  /** The CSS selector axe reports for the node, as its `target` gives it. */
  readonly selector: string;
  /** Why this violation is accepted, in a sentence a reviewer can judge, with the link of the
   *  architect's agreeing comment. */
  readonly reason: string;
  /** The Dispatch issue that owns it, `dispatch://KEY`: the issue that tracks the remaining fixes,
   *  or a child of it. */
  readonly owner: string;
  /** The row of the suite whose claim the fix would change: its e2e file under `e2e/`, its test
   *  title, and a literal of the assertion inside that test that the fix would break. */
  readonly conflictsWith: {
    readonly file: string;
    readonly title: string;
    readonly assertion: string;
  };
}

/** The most entries the list may hold: the count this gate merged with. It only goes down. */
export const ACCESSIBILITY_EXCLUSIONS_CEILING = 0;

export const accessibilityExclusions: readonly AccessibilityExclusion[] = [];
