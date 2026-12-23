import { mkdtempSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig, devices } from "@playwright/test";

// The consumer page's browser rows (consumer/*.e2e.ts), against its production build served by
// Vite's preview server on a port the OS picks. The workers read the port and the build directory
// from the environment the first load set. A built page, unlike the dev server, never reloads
// itself while a row reads it.
async function freePort(): Promise<number> {
  const { promise, resolve, reject } = Promise.withResolvers<number>();
  const server = createServer();
  server.once("error", reject);
  server.listen(0, "127.0.0.1", () => {
    const address = server.address();
    server.close(() =>
      typeof address === "object" && address !== null
        ? resolve(address.port)
        : reject(new Error("no port"))
    );
  });
  return promise;
}

process.env["DESIGN_CONSUMER_PORT"] ??= String(await freePort());
process.env["DESIGN_CONSUMER_OUT"] ??= mkdtempSync(join(tmpdir(), "design-consumer-"));
const port = process.env["DESIGN_CONSUMER_PORT"];
const out = process.env["DESIGN_CONSUMER_OUT"];
const webkit = process.env["DESIGN_CONSUMER_WEBKIT"];
// Under Bazel the page is built in an action (scripts/consumer-browser.sh names it); a manual run
// builds it here.
const built = process.env["DESIGN_CONSUMER_BUILT"];
const preview = `bun x vite preview --config consumer/vite.config.ts --host 127.0.0.1 --port ${port}`;

export default defineConfig({
  testDir: "consumer",
  testMatch: "*.e2e.ts",
  fullyParallel: true,
  forbidOnly: true,
  outputDir: `${out}-results`,
  reporter: "list",
  use: { baseURL: `http://127.0.0.1:${port}` },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    {
      name: "webkit",
      use: {
        ...devices["Desktop Safari"],
        ...(webkit === undefined ? {} : { launchOptions: { executablePath: webkit } }),
      },
    },
  ],
  webServer: {
    command:
      built === undefined
        ? `bun x vite build --config consumer/vite.config.ts --emptyOutDir --outDir ${out} && ${preview} --outDir ${out}`
        : `${preview} --outDir ${built}`,
    url: `http://127.0.0.1:${port}`,
    reuseExistingServer: false,
    timeout: 60_000,
  },
});
