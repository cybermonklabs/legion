import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

// `@vitejs/plugin-react` adds `react` and `react-dom` to `resolve.dedupe`, which makes Vite
// resolve both from this root for every importer, `@legion/design`'s modules included.
// The driver's single-React check (`moduleGraph` in `driver.ts`) must read Vite's ordinary
// resolution, where the package resolves its peer `react` from its own directory: the dedupe
// would hide a second copy. This plugin's `config` hook runs after plugin-react's and removes
// those two entries, and only those.
const resolveReactWithoutDedupe: Plugin = {
  name: "consumer:resolve-react-without-dedupe",
  enforce: "post",
  config({ resolve }) {
    if (resolve?.dedupe)
      resolve.dedupe = resolve.dedupe.filter((name) => name !== "react" && name !== "react-dom");
  },
};

export default defineConfig({
  root: import.meta.dir,
  plugins: [react(), tailwindcss(), resolveReactWithoutDedupe],
  build: { sourcemap: "hidden" },
});
