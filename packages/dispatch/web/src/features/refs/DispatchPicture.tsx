import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { useRefusedReads } from "../../api/page-error";
import { borderDefault } from "../../theme/shell-classes";
import { isPlainClick, openPictureLightbox } from "./picture-lightbox";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { pictureReadKeys, useReferenceHref, useReferenceTarget } from "./reference-target";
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
  readonly linkRoute: DispatchReferenceRoute | undefined;
  readonly route: DispatchReferenceRoute;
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
    const link = anchor.parentElement?.closest("a") ?? undefined;
    pictures.push({
      anchor,
      caption: anchor.getAttribute("data-picture-caption") ?? "",
      key: `picture:${reference}:${index}`,
      linked: link !== undefined,
      linkRoute: parseNodeReference(link?.getAttribute("data-dispatch-ref") ?? ""),
      route,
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
}: {
  caption: string;
  linked: boolean;
  onError: () => void;
  src: string;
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
      loading="lazy"
      onError={onError}
      ref={picture}
      src={src}
    />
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
  variant: "block" | "inline";
}): ReactNode {
  const [failedSrc, setFailedSrc] = useState<string>();
  const page = useReferenceHref(route);
  const opensLink = !useReferenceTarget(linkRoute, { text: false }).missing && linked;
  const named = referencedArtifact(route);
  const pinned = named?.version;
  const latest = useReferenceTarget(
    named !== undefined && pinned === undefined ? route : undefined,
    { text: false }
  ).picture;
  const refused = useRefusedReads()(pictureReadKeys(useQueryClient(), route));
  const src =
    named === undefined || refused
      ? undefined
      : pinned === undefined
        ? latest
        : artifactVersionPath(named.owner, named.slug, pinned);
  if (src === undefined || src === failedSrc) {
    if (opensLink) {
      return <span>{shortForm(route)}</span>;
    }
    const name = refused ? (
      shortForm(route)
    ) : (
      <RefLink address reads="name" route={route} text={caption} />
    );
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
      linked={opensLink}
      onError={() => setFailedSrc(src)}
      src={src}
    />
  );
}
