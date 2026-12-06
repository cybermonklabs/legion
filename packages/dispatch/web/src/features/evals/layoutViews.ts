// What the Evals tab's layout views name (`evals-layout`, dispatch://INFRA-2918): the kinds of eval
// whose large evals view the page applies only once its first screen has painted, so the boxes and
// the two Legion target cards draw from a small view of the same evals until then, and the slugs
// whose primary series the Legion layout view carries whole. Nothing here imports React, the query
// cache or the tab's components: the page's head subscribes the layout views with the first views
// (`firstPaintViews.ts`), and `api/live-views.ts` builds the Legion one's query from these.
import type { EvalKind } from "../../api/queries";

/** The kinds whose evals view the live socket keeps unparsed until the tab's first screen has
 *  painted (`holdTabFrames`, `firstPaint.ts`), each with a layout view of its own that the boxes
 *  are sized from meanwhile: the kinds whose evals frames are the largest. */
export const LAYOUT_KINDS: readonly EvalKind[] = ["legion", "experiment"];

/** The Legion evals the target cards draw (`TARGET_CARDS`, `TargetCards.tsx`), by slug: the Legion
 *  layout view carries each one's primary series whole as its `card`, so the cards draw from the
 *  layout view while the Legion evals view is held. Every Legion layout view the tab opens names
 *  them all, so the cards, the Legion section and the Logged section share one subscription. */
export const LEGION_CARD_SLUGS: readonly string[] = ["legion-work-time", "legion-rework"];
