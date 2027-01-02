import { useUserPreference } from "../../hooks/userPreference";

export const DEFAULT_MARGIN_WIDTH = 384;
export const MIN_MARGIN_WIDTH = 280;
export const MARGIN_WIDTH_STEP = 24;

export function maxMarginWidth(): number {
  return Math.max(MIN_MARGIN_WIDTH, Math.floor(window.innerWidth * 0.6));
}

export function clampMarginWidth(width: number): number {
  return Math.min(Math.max(width, MIN_MARGIN_WIDTH), maxMarginWidth());
}

export function useMarginWidth(): [number, (width: number) => void] {
  return useUserPreference(
    "shell.margin-width",
    (stored) => {
      const width = Number(stored);
      return stored !== null && Number.isInteger(width) ? width : DEFAULT_MARGIN_WIDTH;
    },
    String
  );
}
