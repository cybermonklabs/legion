import { Dialog, DialogPopup } from "@legion/design/ui";
import type { ReactNode } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import { backdrop80 } from "../../theme/classes";
import { usePackageDialog } from "../shell/useDialog";

function PictureViewer({
  caption,
  onClose,
  src,
}: {
  caption: string;
  onClose: () => void;
  src: string;
}): ReactNode {
  const dialog = usePackageDialog({ onClose });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        {...dialog.popup}
        aria-label={caption === "" ? "Picture" : caption}
        backdrop="none"
        className={`cursor-zoom-out p-4 ${backdrop80}`}
        data-testid="picture-lightbox"
        onClick={onClose}
        placement="full"
        surface={false}
      >
        <div className="flex h-full w-full items-center justify-center">
          <img alt={caption} className="max-h-full max-w-full object-contain" src={src} />
        </div>
      </DialogPopup>
    </Dialog>
  );
}

export interface PictureLightbox {
  close(): void;
}

let viewer: { host: HTMLElement; root: Root } | undefined;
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
  if (shown !== undefined) {
    return undefined;
  }
  const root = rootIn(document);
  const lightbox: PictureLightbox = {
    close: () => {
      if (shown !== lightbox) return;
      shown = undefined;
      root.render(null);
    },
  };
  const closeNow = () => flushSync(lightbox.close);
  shown = lightbox;
  opened += 1;
  flushSync(() => {
    root.render(<PictureViewer caption={caption} key={opened} onClose={closeNow} src={src} />);
  });
  return lightbox;
}
