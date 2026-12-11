/** Row entry lists for `e2e/issue-details.diagnostic.stub.e2e.ts`.
 *
 *  Each row draws its own Details control with `page.setContent` and sends no API request, so
 *  its empty entry list fails the row if the page asks for an answer anyway. */
import type { RowSpec } from "../types";

const FILE = "issue-details.diagnostic.stub.e2e.ts";

const STATE = "layout-measure";

/** The rows whose pages read no answer at all. */
const NO_ANSWER_TITLES = [
  "Details still opens when its click returns @pr",
  "Details reports the renderer stopped answering when its click wedges the page @pr",
  "Details reports a responsive renderer when its click does not land @pr",
  "Details reports a completed click that leaves Details shut @pr",
  "Details keeps the normal actionability wait before bounding its click @pr",
  "Details probes a renderer that stops while verifying a completed click @pr",
  "Details never retries a dispatched click with earlier visibility failures @pr",
  "Details retries only once when a pre-dispatch visibility failure recovers @pr",
  "Details retries only once when a pre-dispatch visibility failure still fails @pr",
  "Details bounds a click promise that ignores Playwright's deadline @pr",
  "Details reports a failed JavaScript probe without claiming the renderer answers @pr",
  "the generic click helper reports a renderer that stops answering @pr",
  "Details opens when its state arrives seconds after a completed click @pr",
  "Details reports a renderer that stopped answering before its click, before the action timeout @pr",
  "the generic click helper retries once when a pre-dispatch delay ends its click @pr",
  "the generic click helper never retries a dispatched click @pr",
  "Details reports a renderer that stopped answering before its state is read, before the action timeout @pr",
  "clickWithRendererDiagnosis names a click that never finishes after its trial, before the action timeout @pr",
  "clickExpandedControl names a click that never finishes after its trial, before the action timeout @pr",
  "clickWithRendererDiagnosis keeps its post-trial deadline when a held control's retry wedges the renderer @pr",
  "clickExpandedControl keeps its post-trial deadline when a held control's retry wedges the renderer @pr",
  "a held control with slow answering probes keeps the generic helper's post-trial deadline @pr",
  "clickExpandedControl passes a held control that its retry opens in the last second before the post-trial deadline @pr",
] as const;

export const issueDetailsDiagnosticRows: readonly RowSpec[] = NO_ANSWER_TITLES.map((title) => ({
  file: FILE,
  title,
  state: STATE,
  entries: [],
}));
