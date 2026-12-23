import { type ReactNode, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { artifactVersionPath } from "../../api/client";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { borderDefault } from "../../theme/shell-classes";
import { isPlainClick, openPictureLightbox } from "./picture-lightbox";
import { pictureThumbnailClassName, RefLink } from "./RefLink";
import { useReferenceTarget } from "./reference-target";
import { type DispatchReferenceRoute, parseNodeReference, referencedArtifact } from "./routes";

export interface PictureAnchor {
  readonly anchor: HTMLElement;
  readonly caption: string;
  readonly key: string;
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

export function DispatchPicture({
  caption,
  inInboxScope = false,
  inboxOpenTiming,
  route,
  variant,
}: {
  caption: string;
  inInboxScope?: boolean;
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
  const key = tag === undefined ? undefined : `${tag}\0${src}`;
  // The Inbox open's watch takes a broken picture as no longer loading and demands no entry of
  // it, so a frame between the error and its fallback would end the open without the fallback.
  const failed = () => flushSync(() => setFailedSrc(src));
  return variant === "inline" ? (
    <>
      <img
        alt=""
        className={pictureThumbnailClassName}
        key={key}
        loading="lazy"
        onError={failed}
        src={src}
        {...{ elementtiming: tag }}
      />{" "}
      {caption}
    </>
  ) : (
    <BlockPicture caption={caption} key={key} onError={failed} src={src} tag={tag} />
  );
}
