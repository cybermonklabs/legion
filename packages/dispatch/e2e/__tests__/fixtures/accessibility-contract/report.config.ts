import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";

// This config is the only one that collects the report fixtures. They start no browser or server.
export default defineConfig({
  testDir: fileURLToPath(new URL(".", import.meta.url)),
  testMatch: /sample\.fixture\.ts$/,
  projects: [{ name: "contract-fixture" }],
  workers: 1,
});
