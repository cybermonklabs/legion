import { useContext, useLayoutEffect } from "react";

import type { PictureAnchor } from "./DispatchPicture";
import type { ReferenceAnchor } from "./RefLink";
import { ReferenceReadsHeld } from "./reference-reads-held";

const NO_PICTURES: readonly PictureAnchor[] = [];

export const HELD_IMAGE_SOURCE = "data-held-image-src";

export function releaseHeldImages(root: HTMLElement): void {
  for (const image of root.querySelectorAll(`img[${HELD_IMAGE_SOURCE}]`)) {
    const source = image.getAttribute(HELD_IMAGE_SOURCE);
    if (source !== null) image.setAttribute("src", source);
    image.removeAttribute(HELD_IMAGE_SOURCE);
  }
}

function portalUnderHold(reference: ReferenceAnchor): boolean {
  return reference.holdsPicture || (!reference.wordsKept && reference.marked.length > 0);
}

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
