import { type ReactNode, useEffect, useSyncExternalStore } from "react";

import { AppDialog } from "../shell/AppDialog";

export interface PictureLightbox {
  readonly close: () => void;
}

interface ShownPicture extends PictureLightbox {
  readonly caption: string;
  readonly src: string;
}

let shown: ShownPicture | undefined;
const subscribers = new Set<() => void>();

function setShown(next: ShownPicture | undefined): void {
  shown = next;
  for (const notify of subscribers) {
    notify();
  }
}

function subscribe(notify: () => void): () => void {
  subscribers.add(notify);
  return () => {
    subscribers.delete(notify);
  };
}

export function openPictureLightbox(src: string, caption: string): PictureLightbox | undefined {
  if (shown !== undefined || subscribers.size === 0) return undefined;
  const picture: ShownPicture = {
    caption,
    close: () => {
      if (shown === picture) setShown(undefined);
    },
    src,
  };
  setShown(picture);
  return picture;
}

export function PictureViewerHost(): ReactNode {
  const picture = useSyncExternalStore(subscribe, () => shown);
  useEffect(() => () => setShown(undefined), []);
  if (picture === undefined) {
    return null;
  }
  const { caption, close, src } = picture;
  return (
    <AppDialog
      backdrop={80}
      data-testid="picture-lightbox"
      label={caption === "" ? "Picture" : caption}
      onClickCapture={close}
      onClose={close}
      placement="picture"
    >
      <img alt={caption} className="max-h-full max-w-full object-contain" src={src} />
    </AppDialog>
  );
}
