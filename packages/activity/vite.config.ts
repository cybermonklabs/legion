import { join } from "node:path";
import { fileURLToPath } from "node:url";
import tailwind from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";
import { precompressAssets } from "../dispatch/web/src/precompressed-assets";

// Dispatch's own step: a Brotli and a gzip copy beside each built script and stylesheet, which
// server/assets.ts sends to a client that accepts it.
const precompressedAssets: Plugin = {
  name: "precompressed-assets",
  apply: "build",
  async writeBundle(options) {
    if (options.dir === undefined) {
      throw new Error("precompressed-assets: the build names no output directory");
    }
    await precompressAssets(join(options.dir, "assets"));
  },
};

export default defineConfig({
  root: fileURLToPath(new URL("./web", import.meta.url)),
  plugins: [react(), tailwind(), precompressedAssets],
  server: { proxy: { "/api": `http://127.0.0.1:${process.env.ACTIVITY_PORT ?? 8788}` } },
});
