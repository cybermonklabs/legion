import type { ReactNode } from "react";
import { Navigate } from "react-router-dom";

import type { RouteEntry } from "./route-data";

export function RouteRedirect({ route }: { route: RouteEntry }): ReactNode {
  if (route.redirectTo === undefined) {
    throw new Error(`${route.id}: RouteRedirect requires redirectTo`);
  }
  return <Navigate replace to={route.redirectTo} />;
}
