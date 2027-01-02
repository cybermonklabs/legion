import { type ReactNode, useEffect, useSyncExternalStore } from "react";
import { AppDialog } from "../../components/AppDialog";
import { valueStore } from "../../lib/value-store";
import { ErrorBoundary } from "../shell/ErrorBoundary";

export interface PictureLightbox {
  readonly close: () => void;
}

interface ShownPicture extends PictureLightbox {
  readonly caption: string;
  readonly src: string;
}

const shown = valueStore<ShownPicture | undefined>(undefined);

export function openPictureLightbox(src: string, caption: string): PictureLightbox {
  const picture: ShownPicture = {
    caption,
    close: () => {
      if (shown.get() === picture) shown.set(undefined);
    },
    src,
  };
  shown.set(picture);
  return picture;
}

const closePicture = () => shown.set(undefined);

function PictureViewer({ caption, close, src }: ShownPicture): ReactNode {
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

export function PictureViewerHost(): ReactNode {
  const picture = useSyncExternalStore(shown.subscribe, shown.get);
  useEffect(() => closePicture, []);
  return (
    <ErrorBoundary onDismiss={closePicture} region="the picture" resetKey={picture}>
      {picture === undefined ? null : <PictureViewer {...picture} />}
    </ErrorBoundary>
  );
}
