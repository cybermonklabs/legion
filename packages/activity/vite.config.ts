import { fileURLToPath } from "node:url";
import tailwind from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
// Dispatch's own build step: a Brotli and a gzip copy beside each built script and stylesheet,
// which server/assets.ts sends to a client that accepts it.
import { precompressedAssets } from "../dispatch/web/src/precompressed-assets";
import { apiRoutes } from "./shared/routes";

export default defineConfig({
  root: fileURLToPath(new URL("./web", import.meta.url)),
  plugins: [react(), tailwind(), precompressedAssets],
  server: { proxy: { [apiRoutes.guide]: `http://127.0.0.1:${process.env.ACTIVITY_PORT ?? 8788}` } },
});
