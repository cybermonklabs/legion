import { fileURLToPath } from "node:url";
import tailwind from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  root: fileURLToPath(new URL("./web", import.meta.url)),
  plugins: [react(), tailwind()],
  server: { proxy: { "/api": `http://127.0.0.1:${process.env.ACTIVITY_PORT ?? 8788}` } },
});
