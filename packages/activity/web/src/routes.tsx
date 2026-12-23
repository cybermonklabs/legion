import { type ComponentType, lazy } from "react";
import type { Tree } from "../../shared/types";

export interface ViewProps {
  tree: Tree;
  rootKey: string;
  scopeReadAt?: number;
}

export type View = { id: string; label: string } & (
  | { standalone?: false; clock?: boolean; Component: ComponentType<ViewProps> }
  | { standalone: true; Component: ComponentType }
);

export const views: View[] = [
  {
    id: "timeline",
    label: "Timeline",
    Component: lazy(() =>
      import("./views/timeline").then(({ Timeline }) => ({ default: Timeline }))
    ),
  },
  {
    id: "status-since",
    label: "Status since",
    clock: false,
    Component: lazy(() =>
      import("./views/status-since").then(({ StatusSinceView }) => ({ default: StatusSinceView }))
    ),
  },
  {
    id: "rounds",
    label: "Rounds",
    Component: lazy(() =>
      import("./views/rounds").then(({ RoundsView }) => ({ default: RoundsView }))
    ),
  },
  {
    id: "when-done",
    label: "When done",
    clock: false,
    Component: lazy(() =>
      import("./views/when-done").then(({ WhenDoneView }) => ({ default: WhenDoneView }))
    ),
  },
  {
    id: "ask",
    label: "Ask",
    Component: lazy(() => import("./views/ask").then(({ AskView }) => ({ default: AskView }))),
  },
  {
    id: "discovery",
    label: "Discovery",
    clock: false,
    Component: lazy(() =>
      import("./views/discovery").then(({ DiscoveryView }) => ({ default: DiscoveryView }))
    ),
  },
  {
    id: "fleet",
    label: "Fleet",
    standalone: true,
    Component: lazy(() =>
      import("./views/fleet").then(({ FleetView }) => ({ default: FleetView }))
    ),
  },
];
