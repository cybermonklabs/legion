import type { ComponentType } from "react";
import type { Selection } from "../../shared/contract";

export interface SurfaceProps {
  selection: Selection;
  setSelection: (selection: Selection) => void;
  queryParameters: URLSearchParams;
  setQueryParameters: (next: URLSearchParams) => void;
}

export type SurfaceQueryParameter = { name: string; resetOnScopeChange?: true };

export interface SurfaceDescriptor {
  path: `/${string}`;
  label: string;
  order: number;
  queryParameters?: readonly SurfaceQueryParameter[];
  Component: ComponentType<SurfaceProps>;
}
