import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import type { RouteId } from "./route-data";
import { LAZY_ROUTE_COMPONENTS, type RouteComponent } from "./route-loaders";
import { RouteRedirect } from "./route-redirect";

export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  answers: RouteRedirect,
  replies: RouteRedirect,
  delivery: RouteRedirect,
  machines: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
};
