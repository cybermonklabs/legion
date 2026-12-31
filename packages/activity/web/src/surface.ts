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
  /** False for a surface that reads no window or scope: the header leaves out their pickers. */
  selection?: false;
  /**
   * False for a surface that offers no Ask, such as one served where Ask does not run: the shell
   * leaves out its Ask buttons and its Ctrl+K shortcut.
   */
  ask?: false;
  Component: ComponentType<SurfaceProps>;
}
