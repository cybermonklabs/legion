import type { ComponentType } from "react";
import type { Selection } from "../../shared/contract";

export interface SurfaceProps {
  selection: Selection;
  setSelection: (selection: Selection) => void;
}

export interface SurfaceDescriptor {
  path: `/${string}`;
  label: string;
  order: number;
  Component: ComponentType<SurfaceProps>;
}
