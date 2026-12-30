import { type ReactNode, useEffect, useRef, useState } from "react";

import { artifactVersionPath } from "../../api/client";
import { borderDefault } from "../../theme/shell-classes";
import { isPlainClick, openPictureLightbox } from "./picture-lightbox";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { useReferenceTarget } from "./reference-target";
import { type DispatchReferenceRoute, parseNodeReference, referencedArtifact } from "./routes";

export const PICTURE_SOURCE = "data-picture-src";
export const PICTURE_CAPTION = "data-picture-caption";

interface PictureHost {
  readonly anchor: HTMLElement;
  readonly caption: string;
  readonly key: string;
}

export type PictureAnchor =
  | (PictureHost & { readonly route: DispatchReferenceRoute; readonly src?: undefined })
  | (PictureHost & { readonly route?: undefined; readonly src: string });

export const pictureClassName = `not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom ${borderDefault}`;

export const pictureFrameClassName = `not-prose inline-block h-48 w-full max-w-md overflow-hidden rounded border align-bottom ${borderDefault}`;

const framedPictureClassName = "block size-full cursor-zoom-in object-contain object-left";

const framedCaptionClassName = "block size-full overflow-hidden p-1 text-left text-xs break-all";

export function collectPictureAnchors(root: HTMLElement): PictureAnchor[] {
  const pictures: PictureAnchor[] = [];
  let index = 0;
  for (const anchor of root.querySelectorAll<HTMLElement>(
    `[data-dispatch-picture], [${PICTURE_SOURCE}]`
  )) {
    const caption = anchor.getAttribute(PICTURE_CAPTION) ?? "";
    const src = anchor.getAttribute(PICTURE_SOURCE);
    if (src !== null) {
      pictures.push({ anchor, caption, key: `picture:${src}:${index}`, src });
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
      route,
    });
    index += 1;
  }
  return pictures;
}

function BlockPicture({
  caption,
  framed = false,
  onError,
  src,
}: {
  caption: string;
  framed?: boolean;
  onError: () => void;
  src: string;
}): ReactNode {
  const picture = useRef<HTMLImageElement>(null);
  useEffect(() => {
    const element = picture.current;
    if (element === null) return;
    const host = framed ? element.parentElement : null;
    let lightbox: HTMLDialogElement | undefined;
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
    element.addEventListener("click", open);
    host?.addEventListener("keydown", openByKey);
    return () => {
      element.removeEventListener("click", open);
      host?.removeEventListener("keydown", openByKey);
      lightbox?.close();
    };
  }, [caption, framed, src]);
  return (
    <img
      alt={caption}
      className={framed ? framedPictureClassName : pictureClassName}
      loading="lazy"
      onError={onError}
      ref={picture}
      src={src}
    />
  );
}

export function FramedPicture({ caption, src }: { caption: string; src: string }): ReactNode {
  const [failed, setFailed] = useState(false);
  if (failed) {
    return (
      <span aria-label={caption} className={framedCaptionClassName} role="img">
        {caption}
      </span>
    );
  }
  return (
    // biome-ignore lint/plugin/native-control: the picture itself is the control that opens it at full size; the design Button takes a text label and no className
    <button className="block size-full" type="button">
      <BlockPicture caption={caption} framed onError={() => setFailed(true)} src={src} />
    </button>
  );
}

export function DispatchPicture({
  caption,
  route,
  variant,
}: {
  caption: string;
  route: DispatchReferenceRoute;
  variant: "block" | "framed" | "inline";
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
    return <RefLink address reads="name" route={route} text={caption} />;
  }
  if (variant === "framed") {
    return <BlockPicture caption={caption} framed onError={() => setFailedSrc(src)} src={src} />;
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
    <BlockPicture caption={caption} onError={() => setFailedSrc(src)} src={src} />
  );
}
