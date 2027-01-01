import {
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
} from "react";

const HoldSheetHeight = createContext<() => void>(() => {});
export const SheetHeightHeld = HoldSheetHeight.Provider;

export function useSheetHeight(sheet: RefObject<HTMLElement | null>, open: boolean): () => void {
  const painted = useRef<number>(undefined);
  useLayoutEffect(() => {
    const root = document.documentElement;
    const element = sheet.current;
    if (!open || element === null) return;
    const publish = () => {
      painted.current = element.getBoundingClientRect().height;
      root.style.setProperty("--margin-sheet-height", `${Math.round(painted.current)}px`);
    };
    const letGo = () => {
      element.style.height = "";
    };
    publish();
    const sizes = new ResizeObserver(publish);
    sizes.observe(element);
    element.addEventListener("click", letGo);
    return () => {
      sizes.disconnect();
      element.removeEventListener("click", letGo);
      letGo();
      painted.current = undefined;
      root.style.removeProperty("--margin-sheet-height");
    };
  }, [open, sheet]);
  return useCallback(() => {
    if (sheet.current !== null && painted.current !== undefined) {
      sheet.current.style.height = `${painted.current}px`;
    }
  }, [sheet]);
}

export function useHeldSentenceChange(shown: boolean | undefined): void {
  const hold = useContext(HoldSheetHeight);
  const before = useRef(shown);
  useLayoutEffect(() => {
    const was = before.current;
    before.current = shown;
    if (was !== undefined && shown !== undefined && was !== shown) hold();
  }, [hold, shown]);
}
