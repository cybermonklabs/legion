/** The config e2e/__tests__/shard-split.test.ts lists through e2e/shard-reporter.ts to hold the
 *  rows the placement keeps on one leg, in every shape `groupOf` keeps together: a `serial`
 *  `describe`, which the real config has too (e2e/corpus-snapshot.e2e.ts), and three it has none
 *  of - a `describe` in `default` mode, two `serial` `describe`s of one title, and a project that
 *  does not run its files fully parallel. It is only ever listed, so it starts no browser and no
 *  stack. */
import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: fileURLToPath(new URL(".", import.meta.url)),
  testMatch: /shard-groups\.fixture\.ts$/,
  projects: [
    { fullyParallel: true, name: "parallel" },
    { fullyParallel: false, name: "sequential" },
  ],
});
