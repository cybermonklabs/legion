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

/** How a body draws a run of pictures (`layOutPictureRuns`): two or more pictures of one
 *  paragraph with nothing but line breaks between them. `stacked`, every surface's default, each
 *  under the last, as their line breaks put them; `side-by-side`, which Threads' records take,
 *  in rows (dispatch://INFRA-6935, content REC-19 and O3). */
export type PictureRuns = "side-by-side" | "stacked";

/** A run of pictures laid side by side: each at its own size, as many to a row as the column
 *  holds and the rest on the rows under them, 8 px apart; one wider than the column alone on its
 *  row, scaled down to the column as every picture is (`pictureClassName`). */
const PICTURE_RUN_CLASS = "flex flex-wrap items-end gap-2";

/** A picture's placeholder in a body that lays its pictures out (`side-by-side`): no padding above
 *  or below it. The placeholder is a link, and under a coarse pointer below 1280 px a body's link
 *  takes padding above and below from its line's pitch (`styles.css`'s `.prose a`), 1.6 px on a
 *  14 px line of 20 px, off the design's spacing scale (Part 5, 21.2 rule 2). That padding brings
 *  a link inside a sentence nearer a finger's 24 px; a picture is a press target of its own size.
 *  The rule stands in no cascade layer and Tailwind's utilities do, so only an important utility
 *  stands over it. */
const PICTURE_PLACEHOLDER_CLASS = "py-0!";

/** Whether `node` is a Dispatch picture's placeholder (`collectPictureAnchors`). */
function isPicture(node: Node | null): node is HTMLElement {
  return node instanceof HTMLElement && node.hasAttribute("data-dispatch-picture");
}

/** Whether `node` stands between two pictures of one run: a line break, or white space. */
function isRunBreak(node: Node): boolean {
  return (
    node.nodeName === "BR" || (node.nodeType === Node.TEXT_NODE && node.textContent?.trim() === "")
  );
}

/**
 * Lays every run of pictures in `root` side by side (`PictureRuns`): two or more picture
 * placeholders of one parent with nothing but line breaks and white space between them go into a
 * box of their own (`PICTURE_RUN_CLASS`, marked `data-picture-run`), in their order, and the
 * breaks between them go, as does the line break right after the run's last picture, since the
 * box ends its own line. A placeholder stays the element it is, so the picture its portal draws
 * into it is the same. A lone picture, and a picture with words beside it, stand as they are.
 * Every placeholder, a lone one's too, takes no link padding (`PICTURE_PLACEHOLDER_CLASS`).
 */
export function layOutPictureRuns(root: HTMLElement): void {
  for (const first of root.querySelectorAll<HTMLElement>("[data-dispatch-picture]")) {
    first.classList.add(PICTURE_PLACEHOLDER_CLASS);
    if (first.parentElement?.hasAttribute("data-picture-run") === true) continue;
    let before = first.previousSibling;
    while (before !== null && isRunBreak(before)) before = before.previousSibling;
    if (isPicture(before)) continue;
    const run = [first];
    const between: ChildNode[] = [];
    let gap: ChildNode[] = [];
    for (let next = first.nextSibling; next !== null; next = next.nextSibling) {
      if (isRunBreak(next)) {
        gap.push(next);
      } else if (isPicture(next)) {
        run.push(next);
        between.push(...gap);
        gap = [];
      } else {
        break;
      }
    }
    if (run.length < 2) continue;
    const box = root.ownerDocument.createElement("span");
    box.className = PICTURE_RUN_CLASS;
    box.setAttribute("data-picture-run", "");
    first.before(box);
    for (const node of between) node.remove();
    box.append(...run);
    gap.find((node) => node.nodeName === "BR")?.remove();
  }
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
