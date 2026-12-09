/** The text nodes under `root`, in document order, that `keep` takes. A pass that edits the
 *  words painted into `root` collects them all before it changes one, so its own edits never move
 *  the walk (`linkifyPullRequests`, `RowText.tsx`'s `dropDirectiveLines`, `linkRowReferences`). */
export function textNodes(root: Node, keep: (node: Text) => boolean): Text[] {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Text && keep(node)) texts.push(node);
  }
  return texts;
}
