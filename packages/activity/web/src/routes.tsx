import { type ComponentType, lazy } from "react";
import type { Tree } from "../../shared/types";

export interface ViewProps {
  tree: Tree;
  rootKey: string;
}

type View = { id: string; label: string; clock?: boolean } & (
  | { scope?: true; Component: ComponentType<ViewProps> }
  | { scope: false; Component: ComponentType }
);

export type { View };

export const views: View[] = [
  {
    id: "timeline",
    label: "Timeline",
    Component: lazy(() =>
      import("./views/timeline").then(({ Timeline }) => ({ default: Timeline }))
    ),
  },
];
