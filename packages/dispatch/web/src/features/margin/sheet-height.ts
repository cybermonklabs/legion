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

export function useSheetHeight(
  sheet: RefObject<HTMLElement | null>,
  { open, shown }: { readonly open: boolean; readonly shown: boolean }
): () => void {
  const painted = useRef<number>(undefined);
  useLayoutEffect(() => {
    const root = document.documentElement;
    const element = sheet.current;
    if (!shown || element === null) return;
    const publish = () => {
      painted.current = element.getBoundingClientRect().height;
      root.style.setProperty("--margin-sheet-height", `${Math.round(painted.current)}px`);
    };
    publish();
    const sizes = new ResizeObserver(publish);
    sizes.observe(element);
    return () => {
      sizes.disconnect();
      painted.current = undefined;
      root.style.removeProperty("--margin-sheet-height");
    };
  }, [sheet, shown]);
  useLayoutEffect(() => {
    const element = sheet.current;
    if (!open || element === null) return;
    const letGo = () => {
      element.style.height = "";
    };
    element.addEventListener("click", letGo);
    return () => {
      element.removeEventListener("click", letGo);
      letGo();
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
