import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  root: import.meta.dir,
  plugins: [react(), tailwindcss()],
  build: { sourcemap: "hidden" },
});
