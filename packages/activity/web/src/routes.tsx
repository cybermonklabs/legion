import type { ComponentType } from "react";
import type { Tree } from "../../shared/types";
import { Timeline } from "./views/timeline";

export interface ViewProps {
  tree: Tree;
  rootKey: string;
}

export interface View {
  id: string;
  label: string;
  Component: ComponentType<ViewProps>;
}

export const views: View[] = [{ id: "timeline", label: "Timeline", Component: Timeline }];
