// The script the page's head runs as the document is parsed, before any of the page's own scripts
// has loaded (dispatch://INFRA-2918, T33): `web/vite.config.ts` (`headScript`) bundles this module,
// with every module it imports, into one classic script, and writes it into index.html in place of
// its `<script data-head-script></script>`. So everything it imports stays clear of React, the
// query cache and the shell, whose code is the page's own scripts.
import { bootFirstPaint } from "./features/evals/firstPaintViews";

bootFirstPaint(window.location, Date.now());
