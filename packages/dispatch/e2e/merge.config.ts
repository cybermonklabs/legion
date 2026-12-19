/** The config `playwright merge-reports` joins the legs' blob reports under
 *  (.github/scripts/dispatch-browser-merge-reports.sh). Each blob records the directory its leg
 *  ran the specs from: the checkout for a leg that runs its rows there, and a copy in Bazel's
 *  sandbox, its path the target's own, for an alone target (bazel/bun/runner.sh). merge-reports
 *  refuses blobs of different directories unless a config names the one the merged report takes,
 *  and this one names the specs' own directory, so every row keeps its spec's path. */
import { defineConfig } from "@playwright/test";

export default defineConfig({ testDir: "." });
