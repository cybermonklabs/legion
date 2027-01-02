import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { isPlainClick } from "../../lib/plain-click";
import { borderDefault } from "../../theme/shell-classes";
import { openPictureLightbox, type PictureLightbox } from "./PictureViewer";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { useReferenceHref, useReferenceTarget } from "./reference-target";
import {
  type DispatchReferenceRoute,
  parseNodeReference,
  referencedArtifact,
  shortForm,
} from "./routes";

export const PICTURE_SOURCE = "data-picture-src";
export const PICTURE_CAPTION = "data-picture-caption";

interface PictureHost {
  readonly anchor: HTMLElement;
  readonly caption: string;
  readonly key: string;
  readonly linked: boolean;
  readonly linkRoute: DispatchReferenceRoute | undefined;
}

export type PictureAnchor =
  | (PictureHost & { readonly route: DispatchReferenceRoute; readonly src?: undefined })
  | (PictureHost & { readonly route?: undefined; readonly src: string });

export const pictureClassName = `not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom ${borderDefault}`;

export const pictureFrameClassName = `not-prose inline-block h-48 w-full max-w-md overflow-hidden rounded border align-bottom ${borderDefault}`;

const framedPictureClassName = "block size-full object-contain object-left";

const framedCaptionClassName = "block size-full overflow-hidden p-1 text-left text-xs break-all";

export function collectPictureAnchors(root: HTMLElement): PictureAnchor[] {
  const pictures: PictureAnchor[] = [];
  let index = 0;
  for (const anchor of root.querySelectorAll<HTMLElement>(
    `[data-dispatch-picture], [${PICTURE_SOURCE}]`
  )) {
    const caption = anchor.getAttribute(PICTURE_CAPTION) ?? "";
    const src = anchor.getAttribute(PICTURE_SOURCE);
    const link = anchor.parentElement?.closest("a") ?? undefined;
    const linked = link !== undefined;
    const linkRoute = parseNodeReference(link?.getAttribute("data-dispatch-ref") ?? "");
    if (src !== null) {
      pictures.push({ anchor, caption, key: `picture:${src}:${index}`, linked, linkRoute, src });
      index += 1;
      continue;
    }
    const reference = anchor.getAttribute("data-dispatch-picture") ?? "";
    const route = parseNodeReference(reference);
    if (route === undefined) {
      continue;
    }
    pictures.push({
      anchor,
      caption,
      key: `picture:${reference}:${index}`,
      linked,
      linkRoute,
      route,
    });
    index += 1;
  }
  return pictures;
}

function BlockPicture({
  caption,
  framed = false,
  linked,
  onError,
  src,
}: {
  caption: string;
  framed?: boolean;
  linked: boolean;
  onError: () => void;
  src: string;
}): ReactNode {
  const picture = useRef<HTMLImageElement>(null);
  useEffect(() => {
    const element = picture.current;
    if (element === null || linked) return;
    const host = framed ? element.parentElement : null;
    const pressed = host ?? element;
    let lightbox: PictureLightbox | undefined;
    const show = () => {
      lightbox = openPictureLightbox(element.ownerDocument, src, caption) ?? lightbox;
    };
    const open = (event: MouseEvent) => {
      if (!isPlainClick(event)) return;
      event.preventDefault();
      event.stopPropagation();
      show();
    };
    const openByKey = (event: KeyboardEvent) => {
      if (event.key !== "Enter" && event.key !== " ") return;
      event.preventDefault();
      event.stopPropagation();
      show();
    };
    pressed.addEventListener("click", open);
    host?.addEventListener("keydown", openByKey);
    return () => {
      pressed.removeEventListener("click", open);
      host?.removeEventListener("keydown", openByKey);
      lightbox?.close();
    };
  }, [caption, framed, linked, src]);
  return (
    <img
      alt={caption}
      className={
        framed ? `${framedPictureClassName} ${linked ? "" : "cursor-zoom-in"}` : pictureClassName
      }
      loading="lazy"
      onError={onError}
      ref={picture}
      src={src}
    />
  );
}

function useOpensLink(linked: boolean, linkRoute: DispatchReferenceRoute | undefined): boolean {
  return !useReferenceTarget(linkRoute, { text: false }).missing && linked;
}

export function FramedPicture({
  caption,
  linked,
  linkRoute,
  src,
}: {
  caption: string;
  linked: boolean;
  linkRoute: DispatchReferenceRoute | undefined;
  src: string;
}): ReactNode {
  const [failedSrc, setFailedSrc] = useState<string>();
  const opensLink = useOpensLink(linked, linkRoute);
  if (src === failedSrc) {
    return (
      <span aria-label={caption} className={framedCaptionClassName} role="img">
        {caption}
      </span>
    );
  }
  const picture = (
    <BlockPicture
      caption={caption}
      framed
      linked={opensLink}
      onError={() => setFailedSrc(src)}
      src={src}
    />
  );
  if (opensLink) return picture;
  return (
    // biome-ignore lint/plugin/native-control: the picture itself is the control that opens it at full size; the design Button takes a text label and no className
    <button className="block size-full" type="button">
      {picture}
    </button>
  );
}

export function DispatchPicture({
  caption,
  linked = false,
  linkRoute,
  route,
  variant,
}: {
  caption: string;
  linked?: boolean;
  linkRoute?: DispatchReferenceRoute | undefined;
  route: DispatchReferenceRoute;
  variant: "block" | "framed" | "inline";
}): ReactNode {
  const [failedSrc, setFailedSrc] = useState<string>();
  const page = useReferenceHref(route);
  const opensLink = useOpensLink(linked, linkRoute);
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
    if (opensLink) {
      return <span>{shortForm(route)}</span>;
    }
    const name = <RefLink address reads="name" route={route} text={caption} />;
    return linked ? <a href={page}>{name}</a> : name;
  }
  return variant === "inline" ? (
    <>
      <img
        alt=""
        className={pictureThumbnailClassName}
        loading="lazy"
        onError={() => setFailedSrc(src)}
        src={src}
      />{" "}
      {caption}
    </>
  ) : (
    <BlockPicture
      caption={caption}
      framed={variant === "framed"}
      linked={opensLink}
      onError={() => setFailedSrc(src)}
      src={src}
    />
  );
}
