/**
 * The mark of what the new issue page draws in the body, outside its own element
 * (`[data-issue-page]`): its Outline sheet (`features/issue-page/contents-frame.tsx`), and each
 * panel one of its controls opens (`AnchoredPanel.tsx`). Below 1280 px `styles.css` takes each
 * control inside it that is drawn at the page's own height (`theme/classes.ts`'s
 * `pageControlHeight` and `pageListLine`) out of its 44 px floor (dispatch://INFRA-6968's design,
 * part 4), as it takes the page's own controls out. A module of its own, so the page marks its
 * sheet without importing the panel, which a page opens only through `PanelTrigger.tsx`,
 * `DisplayMenu.tsx` or `MultiSelect.tsx`.
 */
export const ISSUE_LAYER_ATTRIBUTE = "data-issue-layer";

/** The mark on an element, so the attribute is spelled once: `{...ISSUE_LAYER_MARK}`. */
export const ISSUE_LAYER_MARK: Readonly<Record<string, string>> = { [ISSUE_LAYER_ATTRIBUTE]: "" };
