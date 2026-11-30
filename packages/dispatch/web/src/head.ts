// The script the page's head runs as the document is parsed, before any of the page's own scripts
// has loaded (dispatch://INFRA-2918): `web/vite.config.ts` (`headScript`) bundles this module,
// with every module it imports, into one classic script, and writes it into index.html in place of
// its `<script data-head-script></script>`. So everything it imports stays clear of React, the
// query cache and the shell, whose code is the page's own scripts.
//
// On an address of a project's Evals tab it opens the tab's live socket (`bootFirstPaint`) and
// preloads the tab's page's code; on an address that draws the Inbox as it loads, the Inbox's.
// Each is the entry's own chunk first, then that page's whole import closure at low priority, its
// chunk and every chunk it imports but the entry (`preloadAtFirstByte`), so the entry's request
// goes first and no chunk the page needs waits for the entry to run. Every other address preloads
// none of them.
import { bootFirstPaint, evalsTabProject } from "./features/evals/firstPaintViews";
import { inboxAtLoad } from "./features/inbox/inbox-address";
import { preloadAtFirstByte } from "./features/shell/first-byte-code";

bootFirstPaint(window.location, Date.now());
if (evalsTabProject(window.location.pathname) !== null)
  preloadAtFirstByte("project-page", document);
if (inboxAtLoad(window.location.pathname)) preloadAtFirstByte("inbox", document);
