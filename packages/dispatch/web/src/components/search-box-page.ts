import { pageField } from "../theme/classes";

/** `SearchBox`'s colours inside `NoTooltips`, the new issue page's: the page's field (its hairline
 *  rule on the paper, its ink and quiet words, the ink rule while focused), which every box of
 *  that page draws, as `MultiSelect`'s own search does there (its `ON_PAGE`): every colour the
 *  page draws is a page colour (part N's R13). They live here, beside the box, so that file keeps
 *  `main`'s import of its own colours unchanged. */
export const PAGE_SEARCH_BOX = pageField;
