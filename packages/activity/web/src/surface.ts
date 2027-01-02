import type { ComponentType } from "react";
import type { Selection, Window } from "../../shared/contract";

export interface SurfaceProps {
  selection: Selection;
  setSelection: (selection: Selection) => void;
  onWindowRead: (value: { selection: Selection; window: Window }) => void;
  queryParameters: URLSearchParams;
  setQueryParameters: (next: URLSearchParams) => void;
  ask: (selection: Selection, question?: string) => void;
}

export type SurfaceQueryParameter = { name: string; resetOnScopeChange?: true };

export interface SurfaceDescriptor {
  path: `/${string}`;
  label: string;
  order: number;
  queryParameters?: readonly SurfaceQueryParameter[];
  Component: ComponentType<SurfaceProps>;
  /**
   * The path of another view that shows this view's figures for `selection`, or undefined. The
   * shell then replaces the address with that view's, keeping the selection.
   */
  redirect?: (selection: Selection) => `/${string}` | undefined;
}
