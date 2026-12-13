import { useContext, useLayoutEffect } from "react";

import type { PictureAnchor } from "./DispatchPicture";
import type { ReferenceAnchor } from "./RefLink";
import { ReferenceReadsHeld } from "./reference-reads-held";

const NO_PICTURES: readonly PictureAnchor[] = [];

/**
 * Whether a held body keeps the portal of `reference`. A session's or a role's reference keeps
 * it, so a far-off card draws each party its text names by the name the client holds for it, as
 * its byline does: held, that portal reads nothing and follows nothing (`useAgentRegistry`, and
 * the record's stored roles through `useReferenceQuery`, both read from the cache as it renders),
 * and the Conversation draws a far card only once the states of the names it draws have answered
 * (`DrawnTurns`). A reference whose search marks a portal draws keeps it too, so the marks survive
 * the hold; words formatted in part already keep theirs in the host. Every other reference is
 * drawn as its words.
 */
function portalUnderHold(reference: ReferenceAnchor): boolean {
  return (
    reference.route.kind === "agent-session" ||
    reference.route.kind === "role" ||
    (!reference.wordsKept && reference.marked.length > 0)
  );
}

/**
 * A far-off body mounts no picture portal, and no reference portal but those `portalUnderHold`
 * keeps, until its read hold ends. Each portal container otherwise gets about 150 delegated event
 * listeners, and each reference mounts its own observers: a thousand bodies would keep those
 * trees before the reader scrolled to them.
 *
 * The link pass emptied unformatted references for their portals. While held, text nodes restore
 * the words of each reference left without one, and pictures' captions, without parsing HTML.
 * Formatted words and search marks keep their existing drawing. Cleanup and portal mounting share
 * a layout commit, so no frame shows duplicate words and a replacement paint loses no portal
 * lifetime.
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
