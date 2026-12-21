import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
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

/** A picture at its own size, scaled down to the column it sits in and never capped in height,
 *  so a wide figure fills the column; a click opens it at full size (`openPictureLightbox`).
 *  `not-prose` keeps Markdown's figure margins off it, so it sits in its line as a pasted picture
 *  is written. The document editor's picture node view (`features/doc/picture-view.ts`) draws
 *  with the same string, so a picture in a spec and one in a comment are one shape. */
export const pictureClassName = `not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom ${borderDefault}`;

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
  tag,
}: {
  caption: string;
  onError: () => void;
  src: string;
  tag: string | undefined;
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
      {...{ elementtiming: tag }}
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
 * beside its caption. Until a version-less source's summary is read, and for a target that is no
 * picture the browser can draw - a document or another file referenced with the picture syntax,
 * a version whose bytes fail - it reads as a plain reference to it, its `RefLink`. A failed load
 * is that version's: a newer latest version draws again.
 *
 * In the selected Inbox result's scope (`inInboxScope`) the reference's words are marked pending
 * (`data-markdown-pending`) until a version-less source's summary is read, as a body's words are
 * until they format, and the image carries an identifier from its first paint, so the open waits
 * for its load: its body's (`inboxOpenTiming`), or its own (`useInboxOpenElementTiming`) in an
 * inline body, whose words the part around it times in its own text box, as an option's label
 * does. So does the box the reference's words are drawn in where no picture is: a box of its own
 * inside the placeholder link, so Chromium times those words, which a body holding only a picture
 * that fails to load holds alone, and which a part's text box painted before its picture failed
 * never showed. Outside a scope it draws none of these.
 */
export function DispatchPicture({
  caption,
  inInboxScope = false,
  inboxOpenTiming,
  route,
  variant,
}: {
  caption: string;
  /** Whether the body this picture is drawn in is in the selected Inbox result's scope. */
  inInboxScope?: boolean;
  /** The `elementtiming` value of the body this picture is drawn in, in an Inbox open's scope;
   *  none for an inline body. */
  inboxOpenTiming?: string | undefined;
  route: DispatchReferenceRoute;
  variant: "block" | "inline";
}): ReactNode {
  const [failedSrc, setFailedSrc] = useState<string>();
  const ownTiming = useInboxOpenElementTiming();
  const tag = inInboxScope ? (inboxOpenTiming ?? ownTiming) : undefined;
  const named = referencedArtifact(route);
  const pinned = named?.version;
  const latest = useReferenceTarget(
    named !== undefined && pinned === undefined ? route : undefined,
    { text: false }
  );
  const src =
    named === undefined
      ? undefined
      : pinned === undefined
        ? latest.picture
        : artifactVersionPath(named.owner, named.slug, pinned);
  if (src === undefined || src === failedSrc) {
    // A picture names its artifact and nothing else - its caption is the alt text, not words
    // standing in for the artifact - so what is left when no picture can be drawn reads as the
    // artifact's own name, with the caption standing until that name resolves. A picture names
    // its artifact by its address.
    const words = <RefLink address reads="name" route={route} text={caption} />;
    if (!inInboxScope) return words;
    if (pinned === undefined && latest.artifactPending) {
      return <span data-markdown-pending="true">{words}</span>;
    }
    if (tag === undefined) return words;
    return (
      <InboxOpenTextBox
        className="inline-block [text-decoration:inherit]"
        identifier={tag}
        shows={[]}
      >
        {words}
      </InboxOpenTextBox>
    );
  }
  // Chromium times an element's first paint only, so in an Inbox open's scope each version, and
  // each identifier, is a new element; elsewhere the element shown keeps its picture while the
  // new version loads.
  const key = tag === undefined ? undefined : `${tag}\0${src}`;
  return variant === "inline" ? (
    <>
      <img
        alt=""
        className={pictureThumbnailClassName}
        key={key}
        loading="lazy"
        onError={() => setFailedSrc(src)}
        src={src}
        {...{ elementtiming: tag }}
      />{" "}
      {caption}
    </>
  ) : (
    <BlockPicture
      caption={caption}
      key={key}
      onError={() => setFailedSrc(src)}
      src={src}
      tag={tag}
    />
  );
}
