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

/** A read of the Activity API: its path, the selection it reads, and its other parameters. */
export interface ActivityRead {
  path: string;
  selection: Selection;
  query: Record<string, string>;
}

/**
 * A page's first read. The page's own query builds its read with `read`, and the server starts the
 * same read in the page's HTML answer (server/preload.ts), so the two cannot disagree. A module
 * that exports one holds no React: the server imports it.
 */
export interface FirstRead {
  path: `/${string}`;
  queryParameters?: readonly SurfaceQueryParameter[];
  /** The read the page sends first for this address, or null when it sends none. */
  read: (selection: Selection, queryParameters: URLSearchParams) => ActivityRead | null;
}

export interface SurfaceDescriptor {
  path: `/${string}`;
  label: string;
  order: number;
  queryParameters?: readonly SurfaceQueryParameter[];
  Component: ComponentType<SurfaceProps>;
}
