import { useLayoutEffect, useState } from "react";

export const SHELL_BAR_ATTRIBUTE = "data-shell-bar";

export function useShellBarHeight(watch: unknown): number | undefined {
  const [height, setHeight] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    const bar = document.querySelector<HTMLElement>(`[${SHELL_BAR_ATTRIBUTE}]`);
    if (bar === null) {
      setHeight(0);
      return;
    }
    const measure = () => setHeight(bar.offsetHeight);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(bar);
    return () => observer.disconnect();
  }, [watch]);
  return height;
}
