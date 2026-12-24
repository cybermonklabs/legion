import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

export function renderAddress<T>(use: () => T, entries: readonly string[] = ["/page"]) {
  return renderHook(() => ({ back: useNavigate(), location: useLocation(), value: use() }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(MemoryRouter, { initialEntries: [...entries] }, children),
  });
}
