import { type RefObject, useLayoutEffect, useRef } from "react";

export function useDrawn(): RefObject<boolean> {
  const drawn = useRef(false);
  useLayoutEffect(() => {
    drawn.current = true;
    return () => {
      drawn.current = false;
    };
  }, []);
  return drawn;
}
