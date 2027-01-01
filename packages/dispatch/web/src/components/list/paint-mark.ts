import { createContext, useContext } from "react";

export const PaintMark = createContext<string | undefined>(undefined);

export function usePaintMark(fallback: string): string;
export function usePaintMark(): string | undefined;
export function usePaintMark(fallback?: string): string | undefined {
  return useContext(PaintMark) ?? fallback;
}
