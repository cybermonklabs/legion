import { useContext, useLayoutEffect } from "react";

import type { PictureAnchor } from "./DispatchPicture";
import type { ReferenceAnchor } from "./RefLink";
import { ReferenceReadsHeld } from "./reference-reads-held";

const NO_PICTURES: readonly PictureAnchor[] = [];

export const HELD_IMAGE_SOURCE = "data-held-image-src";

/** Restore just the source so an image never requires a replacement paint on scroll. */
export function releaseHeldImages(root: HTMLElement): void {
  for (const image of root.querySelectorAll(`img[${HELD_IMAGE_SOURCE}]`)) {
    const source = image.getAttribute(HELD_IMAGE_SOURCE);
    if (source !== null) image.setAttribute("src", source);
    image.removeAttribute(HELD_IMAGE_SOURCE);
  }
}

/** Search marks drawn by a portal must survive a hold; formatted words already stay in the host. */
function portalUnderHold(reference: ReferenceAnchor): boolean {
  return !reference.wordsKept && reference.marked.length > 0;
}

/**
 * A far-off body mounts neither reference nor picture portals until its read hold ends. Each
 * portal container otherwise gets about 150 delegated event listeners, and each reference mounts
 * its own observers: a thousand bodies would keep those trees before the reader scrolled to them.
 *
 * The link pass emptied unformatted references for their portals. While held, text nodes restore
 * those words and pictures' captions without parsing HTML. Formatted words and search marks keep
 * their existing drawing. Cleanup and portal mounting share a layout commit, so no frame shows
 * duplicate words and a replacement paint loses no portal lifetime.
 */
export function useHeldMarkdown(
  referenceAnchors: readonly ReferenceAnchor[],
  pictureAnchors: readonly PictureAnchor[]
): { references: readonly ReferenceAnchor[]; pictures: readonly PictureAnchor[] } {
  const held = useContext(ReferenceReadsHeld);
  useLayoutEffect(() => {
    if (!held) return;
    const words: Text[] = [];
    const put = (element: HTMLElement, text: string) => {
      const node = document.createTextNode(text);
      element.append(node);
      words.push(node);
    };
    for (const reference of referenceAnchors) {
      if (!reference.wordsKept && !portalUnderHold(reference)) put(reference.host, reference.text);
    }
    for (const picture of pictureAnchors) put(picture.anchor, picture.caption);
    return () => {
      for (const node of words) node.remove();
    };
  }, [held, pictureAnchors, referenceAnchors]);

  return {
    references: held ? referenceAnchors.filter(portalUnderHold) : referenceAnchors,
    pictures: held ? NO_PICTURES : pictureAnchors,
  };
}
