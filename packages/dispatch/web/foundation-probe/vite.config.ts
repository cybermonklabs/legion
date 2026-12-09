import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
import { foundationVariants } from "../foundation-variants";

// Separate build: this page never enters the app's manifest or its byte totals.
export default defineConfig({
  root: fileURLToPath(new URL(".", import.meta.url)),
  plugins: [react(), tailwindcss(), foundationVariants],
  build: { outDir: process.env.FOUNDATION_PROBE_OUT, emptyOutDir: true },
});
