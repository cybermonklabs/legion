import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { borderDefault } from "../../theme/shell-classes";
import { isPlainClick, openPictureLightbox } from "./picture-lightbox";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { useReferenceTarget } from "./reference-target";
import { type DispatchReferenceRoute, parseNodeReference, referencedArtifact } from "./routes";

/** A picture's placeholder in a rendered body, holding the `DispatchPicture` a portal renders
 *  into it: the link the engine's serializer wrote, or the element a surface put in its place
 *  (`MarkdownPreview` keeps no link inside the link it sits in). */
export interface PictureAnchor {
  readonly anchor: HTMLElement;
  readonly caption: string;
  readonly key: string;
  readonly route: DispatchReferenceRoute;
}

/** What every picture of Dispatch's is drawn as, apart from the height it takes: at its own
 *  width, scaled down to the column it sits in, a click opening it at full size
 *  (`openPictureLightbox`). `not-prose` keeps Markdown's figure margins off it, so it sits in
 *  its line as a pasted picture is written. */
const PICTURE_SHAPE =
  "not-prose inline-block w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom";

/** A picture at its own size, never capped in height, so a wide figure fills the column. */
export const pictureClassName = `${PICTURE_SHAPE} h-auto ${borderDefault}`;

/** A picture in a document (`features/doc/picture-view.ts`), at the height the page gives it
 *  before its bytes land: 16rem, whatever the picture turns out to be. A document's picture is
 *  read with its words around it rather than studied, and a click still opens it at full size,
 *  so one height for all of them costs the reader nothing and buys the one thing a height of
 *  the bytes' own cannot: the document is as tall at its first frame as it is once every
 *  picture has loaded. An approval's state chip, Approve and Request changes stand under the
 *  document, and a picture that took its height only on loading moved all three
 *  (dispatch://INFRA-6758/comment/b33d8bfe-1490-4b89-ae77-d958102e50c8, fault 3; c-fixes row
 *  26). The bytes decide the width alone, which moves nothing below. */
export const documentPictureClassName = `${PICTURE_SHAPE} h-64 ${borderDefault}`;

/** Every picture placeholder the engine's serializer wrote into root (`markdown-engine.ts`), with
 *  the caption and the reference its `DispatchPicture` renders. The placeholder's reference is the
 *  one `pictureReference` read as a node's, so it is read as one here too, whatever its length. */
export function collectPictureAnchors(root: HTMLElement): PictureAnchor[] {
  const pictures: PictureAnchor[] = [];
  let index = 0;
  for (const anchor of root.querySelectorAll<HTMLElement>("[data-dispatch-picture]")) {
    const reference = anchor.getAttribute("data-dispatch-picture") ?? "";
    const route = parseNodeReference(reference);
    if (route === undefined) {
      continue;
    }
    pictures.push({
      anchor,
      caption: anchor.getAttribute("data-picture-caption") ?? "",
      key: `picture:${reference}:${index}`,
      route,
    });
    index += 1;
  }
  return pictures;
}

/** The block variant's `<img>`. A plain click opens it at full size; the listener is the
 *  element's own, so it runs before anything listening above the placeholder link (the browser's
 *  navigation, the body's link handling) and keeps the click from them. A modified click is the
 *  link's, which opens the artifact's page. The layer it opened closes when the picture leaves
 *  the page (a body re-rendered or gone, another page). */
function BlockPicture({
  caption,
  onError,
  src,
}: {
  caption: string;
  onError: () => void;
  src: string;
}): ReactNode {
  const picture = useRef<HTMLImageElement>(null);
  useEffect(() => {
    const element = picture.current;
    if (element === null) return;
    let lightbox: HTMLDialogElement | undefined;
    const open = (event: MouseEvent) => {
      if (!isPlainClick(event)) return;
      event.preventDefault();
      event.stopPropagation();
      lightbox = openPictureLightbox(element.ownerDocument, src, caption) ?? lightbox;
    };
    element.addEventListener("click", open);
    return () => {
      element.removeEventListener("click", open);
      lightbox?.close();
    };
  }, [caption, src]);
  return (
    <img
      alt={caption}
      className={pictureClassName}
      loading="lazy"
      onError={onError}
      ref={picture}
      src={src}
    />
  );
}

/**
 * A picture a body embeds, loaded from its version's same-origin bytes route as the reader's
 * browser loads any page resource: the version the source pins, else the artifact's latest, read
 * from the summary its link would read (`useReferenceTarget`'s `picture`), so a source written
 * without `@vN` shows its newest picture and follows a new version when one is uploaded. `block`
 * shows it at its own size, scaled down to the column's width, and opens it at full size on a
 * click; `inline` (a one-line place: an option label, a clamped preview) shows the 40 px thumbnail
 * beside its caption; `line` shows a thumbnail the height of the line it stands in, so a line of
 * text that holds one keeps its own height: an Inbox row or a phone row whose preview held a
 * screenshot stood taller than its neighbours (the second picture round's triage, item 65 and the
 * Inbox list's item 4; the design's Part 5, 21.2 rule 2). Until a version-less source's summary
 * is read, and for a target that is no picture the browser can draw - a document or another file
 * referenced with the picture syntax, a version whose bytes fail - it reads as a plain reference
 * to it, its `RefLink`. A failed load
 * is that version's: a newer latest version draws again.
 */
export function DispatchPicture({
  caption,
  route,
  variant,
}: {
  caption: string;
  route: DispatchReferenceRoute;
  variant: "block" | "inline" | "line";
}): ReactNode {
  const [failedSrc, setFailedSrc] = useState<string>();
  const named = referencedArtifact(route);
  const pinned = named?.version;
  const latest = useReferenceTarget(
    named !== undefined && pinned === undefined ? route : undefined,
    { text: false }
  ).picture;
  const src =
    named === undefined
      ? undefined
      : pinned === undefined
        ? latest
        : artifactVersionPath(named.owner, named.slug, pinned);
  if (src === undefined || src === failedSrc) {
    // A picture names its artifact and nothing else - its caption is the alt text, not words
    // standing in for the artifact - so what is left when no picture can be drawn reads as the
    // artifact's own name, with the caption standing until that name resolves. A picture names
    // its artifact by its address.
    return <RefLink address reads="name" route={route} text={caption} />;
  }
  return variant === "block" ? (
    <BlockPicture caption={caption} onError={() => setFailedSrc(src)} src={src} />
  ) : (
    <>
      <img
        alt=""
        className={variant === "line" ? LINE_THUMBNAIL : pictureThumbnailClassName}
        loading="lazy"
        onError={() => setFailedSrc(src)}
        src={src}
      />{" "}
      {caption}
    </>
  );
}

/** `line`'s thumbnail: a square the height of the line (`1lh`), cut to fill it, standing on the
 *  line's top so the line box takes it without growing. */
const LINE_THUMBNAIL = `not-prose inline-block size-[1lh] shrink-0 rounded border object-cover align-top ${borderDefault}`;
