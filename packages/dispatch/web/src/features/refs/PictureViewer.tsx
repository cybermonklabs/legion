import type { ReactNode } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import { AppDialog } from "../shell/AppDialog";

function PictureViewer({
  caption,
  onClose,
  src,
}: {
  caption: string;
  onClose: () => void;
  src: string;
}): ReactNode {
  return (
    <AppDialog
      backdrop={80}
      data-testid="picture-lightbox"
      label={caption === "" ? "Picture" : caption}
      onClickCapture={onClose}
      onClose={onClose}
      placement="picture"
    >
      <img alt={caption} className="max-h-full max-w-full object-contain" src={src} />
    </AppDialog>
  );
}

export interface PictureLightbox {
  readonly close: () => void;
}

let viewer: { readonly host: HTMLElement; readonly root: Root } | undefined;
let shown: PictureLightbox | undefined;
let opened = 0;

function rootIn(document: Document): Root {
  if (viewer === undefined || !viewer.host.isConnected) {
    viewer?.root.unmount();
    shown = undefined;
    const host = document.createElement("div");
    document.body.append(host);
    viewer = { host, root: createRoot(host) };
  }
  return viewer.root;
}

export function openPictureLightbox(
  document: Document,
  src: string,
  caption: string
): PictureLightbox | undefined {
  const root = rootIn(document);
  if (shown !== undefined) return undefined;
  const lightbox: PictureLightbox = {
    close: () => {
      if (shown !== lightbox) return;
      shown = undefined;
      root.render(null);
    },
  };
  shown = lightbox;
  opened += 1;
  flushSync(() => {
    root.render(
      <PictureViewer
        caption={caption}
        key={opened}
        onClose={() => flushSync(lightbox.close)}
        src={src}
      />
    );
  });
  return lightbox;
}
