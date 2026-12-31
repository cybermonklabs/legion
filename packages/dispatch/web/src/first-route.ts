import { preloadRoute, routeAt } from "./route-loaders";

const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
