import { useLayoutEffect, useState } from "react";

import { remPixels } from "../../lib/rem-pixels";
import { DETAILS_DOCK_ATTRIBUTE } from "./DrawerDock";

export function computeContentsPaneFit({
  frameWidth,
  insetPx,
  railWidth,
  remPx,
}: {
  readonly frameWidth: number;
  readonly insetPx: number;
  readonly railWidth: number;
  readonly remPx: number;
}): { readonly width: number; readonly stands: boolean } {
  const width = Math.min(420, Math.max(280, Math.round(frameWidth / 4)));
  const remainingBody = frameWidth - railWidth - insetPx * 2 - width;
  return { stands: frameWidth >= 64 * remPx && remainingBody >= 600, width };
}

export function useContentsPaneWidth(body: HTMLDivElement | null): number | undefined {
  const [width, setWidth] = useState<number>();
  useLayoutEffect(() => {
    if (body === null) return;
    const main = body.closest("main");
    const dock = body.querySelector<HTMLElement>(`:scope > [${DETAILS_DOCK_ATTRIBUTE}]`);
    const measure = () => {
      const rem = remPixels() || 16;
      const rail =
        main === null ? 0 : Number.parseFloat(getComputedStyle(main).paddingInlineStart) || 0;
      const { stands, width: pane } = computeContentsPaneFit({
        frameWidth: body.clientWidth + rail - (dock?.offsetWidth ?? 0),
        insetPx: 1.5 * rem,
        railWidth: rail,
        remPx: rem,
      });
      setWidth(stands ? pane : undefined);
    };
    measure();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    sizes?.observe(body);
    if (dock !== null) sizes?.observe(dock);
    window.addEventListener("resize", measure);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [body]);
  return width;
}
