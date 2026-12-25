import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { borderDefault } from "../../theme/shell-classes";
import { isPlainClick, openPictureLightbox } from "./picture-lightbox";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { useReferenceTarget } from "./reference-target";
import {
  type DispatchReferenceRoute,
  parseNodeReference,
  referencedArtifact,
  shortForm,
} from "./routes";

export interface PictureAnchor {
  readonly anchor: HTMLElement;
  readonly caption: string;
  readonly key: string;
  readonly linked: boolean;
  readonly route: DispatchReferenceRoute;
  readonly title: string;
}

export const pictureClassName = `not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom ${borderDefault}`;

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
      linked: anchor.parentElement?.closest("a") != null,
      route,
      title: anchor.getAttribute("data-picture-title") ?? "",
    });
    index += 1;
  }
  return pictures;
}

function BlockPicture({
  caption,
  linked,
  onError,
  src,
  title,
}: {
  caption: string;
  linked: boolean;
  onError: () => void;
  src: string;
  title: string;
}): ReactNode {
  const picture = useRef<HTMLImageElement>(null);
  useEffect(() => {
    const element = picture.current;
    if (element === null || linked) return;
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
  }, [caption, linked, src]);
  return (
    <img
      alt={caption}
      className={pictureClassName}
      data-picture-image=""
      loading="lazy"
      onError={onError}
      ref={picture}
      src={src}
      title={title || undefined}
    />
  );
}

export function DispatchPicture({
  caption,
  linked = false,
  route,
  title = "",
  variant,
}: {
  caption: string;
  linked?: boolean;
  route: DispatchReferenceRoute;
  title?: string;
  variant: "block" | "inline";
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
    if (linked) {
      return <span>{shortForm(route)}</span>;
    }
    return <RefLink address reads="name" route={route} text={caption} />;
  }
  return variant === "inline" ? (
    <>
      <img
        alt=""
        className={pictureThumbnailClassName}
        data-picture-image=""
        loading="lazy"
        onError={() => setFailedSrc(src)}
        src={src}
        title={title || undefined}
      />{" "}
      {caption}
    </>
  ) : (
    <BlockPicture
      caption={caption}
      linked={linked}
      onError={() => setFailedSrc(src)}
      src={src}
      title={title}
    />
  );
}
