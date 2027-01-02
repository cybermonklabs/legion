import { loadMarkdownEngineCode } from "./features/refs/markdown-engine-code";
import { preloadRoute, routeAt } from "./route-loaders";

const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
if (firstRoute?.markdown) void loadMarkdownEngineCode().catch(() => undefined);
