/** The words of a link `collectReferenceAnchors` hands the `RefLink` portal (`ReferenceAnchor.text`),
 *  on the element the portal draws into, or on the link where its words stay as drawn: a bare
 *  reference as its author wrote it, or a link's own words, none for a picture's link whose
 *  reference names no artifact. `RefLink` may draw a name in their place; a surface that counts
 *  words as written reads these (`issue-page/row-references.ts`'s `markDrawnAtoms`). It stands
 *  in a module of its own, which imports nothing, so a reader of it loads no rendering. */
export const REFERENCE_WORDS = "data-dispatch-words";
