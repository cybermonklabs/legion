/** The equal-frame reading of the new issue page: a body-only load of a candidate, and for a
 *  pair a reference loaded at the candidate's body width B, compared box for box once the
 *  reference's shell inputs match the candidate's (`bodyReferenceStyle`). `checkLayout`
 *  (`e2e/layout-check.ts`) runs it for each read of the plan (`e2e/layout-reads.ts`) that is not
 *  a plain route read. */
import { expect, type Page } from "@playwright/test";

import {
  type CheckedEditorBoxCap,
  judgeEditorBoxCaps,
  readEditorBoxCaps,
} from "./layout-editor-box";
import { measureIssueGeometry } from "./layout-issue-measure";
import {
  judgeIssueGeometry,
  judgeIssuePair,
  judgeWidths,
  type LayoutFailure,
  placeText,
  type ReadingPlace,
} from "./layout-judges";
import {
  exerciseContentsSwitch,
  expectContentsFit,
  expectWholeRenderedText,
  prepareWholeText,
  readBodyInput,
  resizeBodyInput,
} from "./layout-proof";
import type { LayoutRead } from "./layout-reads";
import type { LayoutRoute, LayoutSeed, LayoutState } from "./layout-routes";
import { settleForComparison } from "./layout-settle";
import type { FrameReading } from "./layout-width-measure";
import type { RouteAnsweredRequests } from "./review-routes";

/** Supply the candidate's rail allocation below the shell's navigation breakpoint. */
const WITH_RAIL_ROOM = `
  [data-page-frame] > div { --issue-rail-width: 3.5rem !important; }
  [data-issue-page] [aria-label="Open navigation"] { display: none !important; }
`;

// Mirror the box-changing declarations of the touch floor: styles.css's
// `@media (width < 80rem) and (any-pointer: coarse)` blocks, the classes of its `touch-floor`
// variant, and a `max-xl:` class a control carries that sizes it for touch. The first two hold
// only where a pointer of the device is coarse, which a desktop row's browser reports as fine, so
// there they take nothing off; they hold the reading wherever a row's browser does report a coarse
// pointer. The touch floor belongs to the shell, so compare without it when only the reference
// window has it. Keep every other window rule in the comparison. The growing text box
// keeps its own min-h-24 without the floor. The badge trigger's existing 6 px overhang
// is a viewport touch target at either pointer, so its margins are normalized too.
const WITHOUT_TOUCH_FLOOR = `
  input, select, textarea,
  [data-issue-page] [data-issue-header] :is(select, textarea):not([role="menu"] *):not([role="dialog"] *) {
    font-size: revert-layer;
  }
  button, a:not(.prose a):not(.dispatch-inline-link),
  input:not([type="checkbox"]):not([type="radio"]), select, textarea,
  [data-filter-row] :is(button, a, input, select):not([role="menu"] *):not([role="dialog"] *),
  [data-issue-page] [data-issue-header] :is(button, a, select, textarea):not([role="menu"] *):not([role="dialog"] *) {
    min-width: revert-layer;
    min-height: revert-layer;
  }
  button, a:not(.prose a):not(.dispatch-inline-link) {
    display: revert-layer;
    align-items: revert-layer;
  }
  .prose a, .dispatch-inline-link { padding-block: revert-layer; }
  label:has(input[type="checkbox"]), label:has(input[type="radio"]) { min-height: revert-layer; }
  @layer utilities {
    [class~="min-h-24"][class~="touch-floor:min-h-[calc(2lh+1rem+2px)]!"] { min-height: 6rem !important; }
    [class~="layout-md:max-xl:-my-1.5"] { margin-block: 0; }
  }
`;

/** Only checked shell inputs may differ between equal-B drawings: the shared inset, the rail,
 *  the touch floor, and two heights that come from the window and from the identity band laid
 *  out at P, not from B: the staged editor box's cap (`holdBoxInRow`) and the Contents pane's
 *  height (`IssueContentsPane`). */
export function bodyReferenceStyle(
  candidate: FrameReading,
  referenceViewport: number,
  editorBox?: CheckedEditorBoxCap,
  contentsPane?: number
): string {
  const inset = candidate.page.right - candidate.page.left >= 48 * candidate.rem ? 24 : 14;
  return (
    `[data-page-frame] > div { --page-inset: ${inset}px !important; }\n` +
    (referenceViewport < 768 && candidate.rail === 56 ? WITH_RAIL_ROOM : "") +
    (candidate.viewport >= 1280 && referenceViewport < 1280 ? WITHOUT_TOUCH_FLOOR : "") +
    (editorBox === undefined
      ? ""
      : `[data-node-row][data-row-key=${JSON.stringify(editorBox.rowKey)}] [data-editor-box] { max-height: ${editorBox.cap}px !important; }\n`) +
    (contentsPane === undefined
      ? ""
      : `[data-testid="issue-contents"] { height: ${contentsPane}px !important; }\n`)
  );
}

/** Reads one `read` of the plan that is not a plain route read. It loads the candidate body-only
 *  and holds it, as drawn, to its widths, its geometry and its staged editor box's cap; the
 *  inset, Contents switch and text resize reads then check their own claim on that load alone.
 *  A pair loads a reference at the candidate's measured B, holds it as drawn to the same rules,
 *  matches its shell inputs to the candidate's, and adds to `failures` where the two bodies
 *  differ. `load` and `openRoute` are `checkLayout`'s own (`e2e/layout-check.ts`), so each load
 *  and each way in here behaves as in a route read, and `checkLayout` names whatever this throws
 *  as the reading's failure. */
export async function readEqualFrame({
  page,
  seed,
  route,
  place,
  read,
  state,
  inFlight,
  load,
  openRoute,
  failures,
}: {
  readonly page: Page;
  readonly seed: LayoutSeed;
  readonly route: LayoutRoute;
  readonly place: ReadingPlace;
  readonly read: Exclude<LayoutRead, { readonly kind: "route" }>;
  readonly state: LayoutState | undefined;
  readonly inFlight: RouteAnsweredRequests["inFlight"];
  readonly load: (width: number, body?: number) => Promise<void>;
  readonly openRoute: (bodyOnly: boolean, loadName?: string) => Promise<void>;
  readonly failures: LayoutFailure[];
}): Promise<void> {
  await load(read.width, read.body);
  // Every body-only load takes the route's way in, with the external panels left closed.
  await openRoute(true, "candidate");
  await state?.act(page, seed);
  await settleForComparison(page, inFlight);
  const candidate = await readBodyInput(page, read.width, read.body);
  // These checks must pass on BOTH original loads, before any normalization can mask a fault.
  expect(
    judgeWidths(place, candidate).map(({ message }) => message),
    "unmodified candidate P/B/font/rail/inset"
  ).toEqual([]);
  const frames = candidate.frames;
  if (frames === undefined) throw new Error("The candidate has no measured P/B inputs");
  const body = frames.body.right - frames.body.left;
  // The original candidate is settled; validate Referenced by before any shell normalization.
  const originalCandidate = await page.evaluate(measureIssueGeometry, {
    snapshot: true,
    comparisonViewport: read.kind === "pair" ? body : undefined,
  });
  expect(
    judgeIssueGeometry(place, originalCandidate).map(({ message }) => message),
    "unmodified candidate geometry and Referenced by placement/inset edges"
  ).toEqual([]);
  const candidateBox = judgeEditorBoxCaps(
    `${placeText(place)}, unmodified candidate`,
    await page.evaluate(readEditorBoxCaps)
  );
  expect(candidateBox.failures, "unmodified candidate staged editor box cap").toEqual([]);
  if (read.kind === "inset") {
    expect(frames.page.right - frames.page.left, "declared P").toBe(896);
    expect(frames.body.right - frames.body.left, "declared B").toBe(544);
    expect(candidate.column?.inset, "P, not B, chooses the inset").toBe(24);
    return;
  }
  if (read.kind === "contents-switch") {
    await exerciseContentsSwitch(page);
    return;
  }
  if (read.kind === "text-resize") {
    const expectedNode = await prepareWholeText(page, seed, route.issueView);
    await settleForComparison(page, inFlight);
    await expectWholeRenderedText(page, expectedNode);
    await resizeBodyInput(page, 640);
    await settleForComparison(page, inFlight);
    await expectWholeRenderedText(page, expectedNode);
    await resizeBodyInput(page, 1056);
    await settleForComparison(page, inFlight);
    await expectWholeRenderedText(page, expectedNode);
    return;
  }
  if (route.issueView === "conversation" && read.body !== undefined && !state?.pinnedFoot)
    await expectContentsFit(page, true);
  const open = originalCandidate;
  // The candidate's Contents pane height, which its own rule checked above.
  const candidatePane = open.snapshot?.elements.find((entry) => entry.contentsHeight !== undefined)
    ?.box.height;
  expect(Number.isInteger(body), "the live measured B must be an exact viewport input").toBe(true);
  await load(body, read.body === undefined ? undefined : body);
  await openRoute(true, `reference at ${body} px`);
  await state?.act(page, seed);
  await settleForComparison(page, inFlight);
  const reference = await readBodyInput(page, body, read.body === undefined ? undefined : body);
  expect(
    judgeWidths({ ...place, width: body }, reference).map(({ message }) => message),
    "unmodified reference P/B/font/rail/inset"
  ).toEqual([]);
  expect(
    reference.frames === undefined
      ? undefined
      : reference.frames.body.right - reference.frames.body.left,
    "measured reference B equals candidate B"
  ).toBe(body);
  // The original reference is settled; its independent edges must pass before normalization.
  const originalReference = await page.evaluate(measureIssueGeometry, {
    snapshot: true,
    comparisonViewport: read.width,
  });
  expect(
    judgeIssueGeometry({ ...place, width: body }, originalReference).map(({ message }) => message),
    "unmodified reference geometry and Referenced by placement/inset edges"
  ).toEqual([]);
  expect(
    judgeEditorBoxCaps(
      `${placeText({ ...place, width: body })}, unmodified reference`,
      await page.evaluate(readEditorBoxCaps)
    ).failures,
    "unmodified reference staged editor box cap"
  ).toEqual([]);
  await page.addStyleTag({
    content: bodyReferenceStyle(frames, body, candidateBox.checked, candidatePane),
  });
  await settleForComparison(page, inFlight);
  expect(
    await page.locator("[data-body-frame]").evaluate((el) => el.getBoundingClientRect().width),
    "shell normalization must not change B"
  ).toBe(body);
  // The normalized reference is settled; retain its actual B without reapplying original insets.
  const closed = await page.evaluate(measureIssueGeometry, {
    snapshot: true,
    originalInsets: false,
    comparisonViewport: read.width,
    contentsHeight: candidatePane,
  });
  expect(
    judgeIssueGeometry({ ...place, width: body }, closed).map(({ message }) => message),
    "normalized reference geometry and restored measurement probe"
  ).toEqual([]);
  if (open.snapshot === undefined || closed.snapshot === undefined)
    throw new Error("A real body snapshot is missing");
  failures.push(...judgeIssuePair(place, body, open.snapshot, closed.snapshot));
}
