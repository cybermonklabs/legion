// The first preload of `test:web` and `test:harness`: renders the contribution index before any test
// module loads it. Bun finishes a preload's top-level await before it loads the next preload, and
// each parallel worker runs it; render.ts writes a module only when its text changes, through a
// rename, so the workers leave one whole file.

import { renderContributions } from "./render";

await renderContributions();
