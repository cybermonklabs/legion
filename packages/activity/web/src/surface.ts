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
  /** Set on a surface that only the history server serves: only the history build shows it. */
  historyServer?: true;
  Component: ComponentType<SurfaceProps>;
}

/**
 * The surfaces a build shows, in their order: the history build (`bun run build:history`) shows
 * only the surfaces the history server serves, and the main build shows every other one.
 */
export function shownSurfaces<Surface extends Pick<SurfaceDescriptor, "historyServer">>(
  all: readonly Surface[],
  historyBuild: boolean
): Surface[] {
  return all.filter((surface) => (surface.historyServer === true) === historyBuild);
}
