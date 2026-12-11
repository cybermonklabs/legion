import { approvalPill } from "@legion/design/theme/classes";
import type { ArtifactApproval } from "../api/types";
import {
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  pageStatusDoneText,
  pageWaitingChip,
} from "../theme/classes";
import { pageMutedText } from "../theme/shell-classes";

/** Whether `state` is one of `approvalPill`'s own keys, which are every approval state this
 *  build has an outline for. */
function isApprovalTone(state: string): state is keyof typeof approvalPill {
  return Object.hasOwn(approvalPill, state);
}

/** `state` as the outline the chip wears. The route table carries the state as a plain string;
 *  one this build does not know wears the draft outline - the neutral one - while
 *  `approvalLabel` shows the word itself, so the chip is drawn rather than left unpainted. */
function approvalTone(state: string): keyof typeof approvalPill {
  return isApprovalTone(state) ? state : "draft";
}

/** Each approval outline in the new issue page's colours, for a chip drawn inside `NoTooltips`:
 *  the prototype's `.pill`, a rule in the colour of its words on the page's paper. Approved is
 *  the passed green and changes requested the failed red; a request that waits, or an approval
 *  the document has moved past, is the page's waiting chip, its one warning; a draft keeps its
 *  dashed rule, in the hairline grey, with the muted words. The words say the state; the
 *  colour repeats it. */
const pageApprovalPill: Record<keyof typeof approvalPill, string> = {
  approved: `border-page-passed ${pagePaperBg} ${pageStatusDoneText}`,
  awaiting: pageWaitingChip,
  changes_requested: `border-page-failed ${pagePaperBg} ${pageFailedText}`,
  draft: `border-dashed ${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  stale: pageWaitingChip,
};

/** The approval pill's full class string, for hosts whose chip must stay an interactive
 * element (ApprovalChip's button opens the review history) while looking identical.
 *
 * It wraps and it shrinks, for every host that draws it: the longest label the chip can carry
 * (`Awaiting approval of spec.md v1 and verification.md v1`, one request covering a spec and
 * its Verification document) is wider than a 320 px phone, and a pill that could neither wrap
 * nor shrink pushed the whole page sideways. The label is never clamped, ellipsized or hidden
 * behind a `title`, so a phone reader still reads all of it; `[overflow-wrap:anywhere]` is what
 * lets a long document name break, and so drops the pill's min-content width to something a
 * narrow row can hold. Both utilities belong to this one string rather than being appended by a
 * host, for the reason `@legion/design/components/Pill`'s `pillShapeClassName` records:
 * two conflicting Tailwind utilities are settled by generated CSS order, not attribute order.
 *
 * `compact` is the new issue page header's: the prototype's `.pill`, 12 px type on an 18 px
 * line inside its rule, and 24 px tall at every width, the height of every other control on
 * that line: the chip is a button, and a 24 px target holds at every width (WCAG 2.5.8).
 * `default` is every other host's. `onPage` is a host's inside `NoTooltips`, which draws the
 * outline in that page's colours (`pageApprovalPill`). */
export function approvalPillClassName(
  state: ArtifactApproval["state"],
  size: "compact" | "default" = "default",
  onPage = false
): string {
  const height = size === "compact" ? "min-h-6 py-0 leading-[18px]" : "py-1";
  return `inline-flex min-w-0 items-center rounded-full border px-2 ${height} text-center text-xs font-medium [overflow-wrap:anywhere] ${(onPage ? pageApprovalPill : approvalPill)[approvalTone(state)]}`;
}
