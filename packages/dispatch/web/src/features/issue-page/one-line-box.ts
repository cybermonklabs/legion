/** The room one line has, measured from the page's own type. Its own module so that a reader of
 *  the plan chart does not load the outline's reading of a line and its references. */
import { type RefObject, useLayoutEffect, useState } from "react";

import { remPixels } from "../../lib/rem-pixels";

export interface OneLineBox {
  readonly family: string;
  readonly rem: number;
  readonly width: number;
  readonly widthOf: (text: string, size: number, weight?: number) => number;
}

export function useOneLineBox(tree: RefObject<HTMLElement | null>): OneLineBox | undefined {
  const [box, setBox] = useState<OneLineBox | undefined>(undefined);
  useLayoutEffect(() => {
    const element = tree.current;
    if (element === null) return;
    const context = document.createElement("canvas").getContext("2d");
    if (context === null) return;
    let width = element.getBoundingClientRect().width;
    const read = (faces: boolean) => {
      const family = window.getComputedStyle(element).fontFamily;
      const rem = remPixels();
      if (!(width > 0 && rem > 0)) return;
      setBox((held) => {
        if (!faces && held?.width === width && held.rem === rem && held.family === family) {
          return held;
        }
        let set = "";
        return {
          family,
          rem,
          width,
          widthOf: (text, size, weight) => {
            const font = `${weight === undefined ? "" : `${weight} `}${size * rem}px ${family}`;
            if (font !== set) {
              context.font = font;
              set = font;
            }
            return context.measureText(text).width;
          },
        };
      });
    };
    read(false);
    const fonts = "fonts" in document ? document.fonts : undefined;
    const loaded = () => read(true);
    fonts?.addEventListener("loadingdone", loaded);
    const observer =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver((entries) => {
            const entry = entries[entries.length - 1];
            if (entry === undefined) return;
            width = entry.contentRect.width;
            read(false);
          });
    observer?.observe(element);
    return () => {
      fonts?.removeEventListener("loadingdone", loaded);
      observer?.disconnect();
    };
  }, [tree]);
  return box;
}
