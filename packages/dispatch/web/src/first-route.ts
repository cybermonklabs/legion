import { startAskCardFor } from "./features/inbox/ask-card-code";
import { startConversationTabAt } from "./features/issue/conversation-tab-code";
import { loadMarkdownEngineCode } from "./features/refs/markdown-engine-code";
import { preloadRoute, routeAt } from "./route-loaders";

const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
if (firstRoute?.markdown) void loadMarkdownEngineCode().catch(() => undefined);
startAskCardFor(firstRoute?.id);
if (firstRoute?.id === "issue")
  startConversationTabAt(window.location.pathname, window.location.search);
