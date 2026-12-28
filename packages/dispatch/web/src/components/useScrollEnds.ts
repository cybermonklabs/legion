import { useLayoutEffect, useState } from "react";

import { observeStrip } from "../hooks/observe-strip";
import { scrollFadeTrailing } from "../theme/classes";

interface ScrollEnds {
  readonly ref: (node: HTMLElement | null) => void;
  readonly fade: string;
}

export function useScrollEnds(): ScrollEnds {
  const [node, ref] = useState<HTMLElement | null>(null);
  const [trailing, setTrailing] = useState(false);
  useLayoutEffect(() => {
    if (node === null) {
      return;
    }
    const measure = () => {
      setTrailing(node.scrollWidth - node.clientWidth - node.scrollLeft > 1);
    };
    const stop = observeStrip(node, measure, {
      characterData: true,
      childList: true,
      subtree: true,
    });
    node.addEventListener("scroll", measure, { passive: true });
    measure();
    return () => {
      node.removeEventListener("scroll", measure);
      stop();
    };
  }, [node]);
  return { fade: trailing ? scrollFadeTrailing : "", ref };
}
