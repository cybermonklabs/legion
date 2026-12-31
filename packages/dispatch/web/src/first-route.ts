import { loadMarkdownEngineCode } from "./features/refs/markdown-engine-code";
import { routeAt } from "./route-loaders";

const firstRoute = routeAt(window.location.pathname);
if (firstRoute?.markdown) void loadMarkdownEngineCode().catch(() => undefined);
