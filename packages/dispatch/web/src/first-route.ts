new MutationObserver((changes) => {
  for (const change of changes)
    for (const node of change.addedNodes)
      if (node instanceof HTMLLinkElement && node.rel === "modulepreload") void fetch(node.href, { cache: "no-store" });
}).observe(document.head, { childList: true });
import { loadMarkdownEngineCode } from "./features/refs/markdown-engine-code";
import { preloadRoute, routeAt } from "./route-loaders";

const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
if (firstRoute?.markdown) void loadMarkdownEngineCode().catch(() => undefined);
