import { type RefObject, useLayoutEffect } from "react";

function sizesToText(): boolean {
  return typeof CSS !== "undefined" && CSS.supports?.("field-sizing", "content") === true;
}

export function useFitTextarea(box: RefObject<HTMLTextAreaElement | null>, value: string): void {
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null || sizesToText()) return;
    element.style.height = "auto";
    if (value !== "" && element.scrollHeight > 0) {
      element.style.height = `${element.scrollHeight + 2}px`;
    }
  }, [box, value]);
}
