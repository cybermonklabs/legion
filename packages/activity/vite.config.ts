import { fileURLToPath } from "node:url";
import tailwind from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

const web = (path: string) => fileURLToPath(new URL(`./web/${path}`, import.meta.url));

/** The mode of the history server's build: `vite build --mode history` (`bun run build:history`). */
export const historyMode = "history";

/**
 * In the history server's build, history-routes.tsx stands in for routes.tsx: that build holds only
 * the issue history page. The main build's routes.tsx leaves the page out, so it holds none of it.
 */
function historyRoutes(): Plugin {
  const routes = web("src/routes.tsx");
  return {
    name: "activity-history-routes",
    enforce: "pre",
    async resolveId(source, importer, options) {
      if (!importer || !source.endsWith("routes")) return null;
      const resolved = await this.resolve(source, importer, { ...options, skipSelf: true });
      return resolved?.id === routes ? web("src/history-routes.tsx") : null;
    },
  };
}

export default defineConfig(({ mode }) => ({
  root: fileURLToPath(new URL("./web", import.meta.url)),
  plugins: [react(), tailwind(), ...(mode === historyMode ? [historyRoutes()] : [])],
  server: { proxy: { "/api": `http://127.0.0.1:${process.env.ACTIVITY_PORT ?? 8788}` } },
}));
