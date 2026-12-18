/**
 * The math acceptance driver. It runs the browser checks of native math (`packages/dispatch/README.md`,
 * "Application shape", says what the dashboard does with math), with the test settings
 * `e2e/README.md` names for math creation, on databases of this invocation's own, never the DSN's
 * base database.
 *
 * In an issue pod, keep a browser download under `$TMPDIR`:
 * `PLAYWRIGHT_BROWSERS_PATH="$TMPDIR/math-playwright" bunx --cwd packages/dispatch playwright install chromium`.
 * Set that same `PLAYWRIGHT_BROWSERS_PATH` on each command below. Run them from the repository root,
 * with `LEGION_TEST_PG_DSN` pointing at the test PostgreSQL server.
 *
 * The ordinary check compares this change with its merge base, the commit it is compared with,
 * built apart. The archive is only a build input, not another editing workspace:
 *
 *     math_base=$(mktemp -d "$TMPDIR/math-base.XXXXXX")
 *     (set -o pipefail; git archive "$(git merge-base HEAD origin/main)" | tar -x -C "$math_base")
 *     bun install --cwd "$math_base" --frozen-lockfile --cache-dir "$TMPDIR/bun-math-release-cache"
 *     GOMAXPROCS=2 go build -C "$math_base/packages/envoy" -p 2 -o "$math_base/dispatch-base" ./cmd/dispatch
 *     bun run --cwd "$math_base/packages/dispatch" build:contracts
 *     NODE_OPTIONS=--max-old-space-size=4096 bun run --cwd "$math_base/packages/dispatch" build:web
 *
 * Then the three checks:
 *
 *     bun run --cwd packages/dispatch build:contracts
 *     NODE_OPTIONS=--max-old-space-size=4096 bun run --cwd packages/dispatch build:web
 *     DISPATCH_MATH_BASE_SERVER_BIN="$math_base/dispatch-base" \
 *       DISPATCH_MATH_BASE_WEB_DIST="$math_base/packages/dispatch/web/dist" \
 *       bun packages/dispatch/e2e/math-acceptance.ts ordinary
 *     math_web_staged=$(mktemp -d "$TMPDIR/math-web-staged.XXXXXX")
 *     DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_CREATE_STAGED=1 NODE_OPTIONS=--max-old-space-size=4096 \
 *       bun run --cwd packages/dispatch build:web --outDir "$math_web_staged"
 *     DISPATCH_E2E_SERVER_WEB_DIST="$math_web_staged" bun packages/dispatch/e2e/math-acceptance.ts source
 *     DISPATCH_E2E_SERVER_WEB_DIST="$math_web_staged" bun packages/dispatch/e2e/math-acceptance.ts staged
 *     rm -rf -- "$math_base"
 *     rm -rf -- "$math_web_staged"
 *
 * The driver creates and drops its own databases, never the database named in the DSN.
 * It runs the named Playwright files one after another with `--project=chromium --workers=1`.
 * The ordinary check runs the merge base's server and dashboard, then this change's.
 * Actual `dispatch` comment, ask and message writes retain the original bytes.
 * The original document upload's disposition and `/markdown/round-trip` response must match the
 * base byte for byte.
 * The check also uploads the accepted canonical spelling, compares the stored text and all four
 * surfaces' drawn paragraphs and code, and proves that neither dashboard fetches KaTeX.
 * On this change's server alone it then rebuilds documents with no test setting
 * (`e2e/math-rebuild.e2e.ts`): one whose latest version holds both math nodes and carries
 * `renderer_version` 100, the fixed math-grammar boundary (`pmdoc.MathRendererVersion`), and
 * whose stored history does not load, comes back through `POST /api/v1/artifacts/{id}/rebuild`
 * with both formulas as math nodes in the editor. A word changed beside each formula saves,
 * and `dispatch doc-read` reads the changed words and each formula byte for byte.
 * The head's actual saved version is stamped 100 and rebuilds again with both formulas intact.
 * In the ordinary dashboard's editor it then changes one formula's source, saves and reopens the
 * document, and `dispatch doc-read` reads the changed source and the other formula byte for byte;
 * a later rebuild of that saved version holds both formulas, the changed source among them
 * (`e2e/math-source-rebuild.e2e.ts`).
 * Replacing the last formula beside literal `$x$` with literal `$y$` stores a new version whose
 * rebuild holds no formula. Versions stamped 4, 5 or 99 rebuild dollars as text, while 100 and a
 * future math-grammar stamp preserve formulas.
 * The source check uses both ordinary and staged dashboards against a staged server, edits
 * existing math, checks a second browser and reads the saved document through `dispatch doc-read`.
 * It also replaces text inside an inline formula's source and inside a display formula's source
 * with `dispatch doc-edit`, and comments through `dispatch comment` with a quote inside an inline
 * formula's source, which is refused in words that name the formula, and with a quote holding the
 * whole formula and the words beside it, which is taken with that quote.
 * It also erases inline and display source, applies selection formatting, and types new formulas
 * only on the staged dashboard.
 * It also moves the caret into a formula with an arrow key from either edge, types a letter, and
 * checks that the saved text keeps the formula.
 * It also selects from a formula's left edge to the end of its line with Shift+End, applies bold,
 * and checks that the saved text holds one bold mark around the formula.
 * The source check also edits a linked formula, reopens it in the peer browser, and verifies
 * updated and removed link and strong marks through real CLI saves.
 * The staged check reads document, version, comment, ask and message formulas on both dashboards,
 * including a formula inside a Dispatch reference link.
 * Live turns carry Markdown rather than a stored tree: they draw formulas on the staged dashboard
 * and keep the earlier parse on the ordinary dashboard.
 * It opens a no-math page in a fresh context to check lazy loading.
 * It also holds each formula to its own boxes on a comment, a document version and the editor
 * (`e2e/math-box.e2e.ts`; an inline formula's boxes are its line fragments and the pieces KaTeX
 * lays out): nothing it paints, and no element it draws, reaches out of them, no point of the
 * words around it is covered, the clip cuts nothing of an honest formula, and each piece of an
 * inline formula keeps its baseline on its line's.
 * CLI output, browser request lists and those readings are Playwright attachments under the
 * driver's printed `$TMPDIR/math-evidence-*` directory.
 * The shared inputs are `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/math-*.md`;
 * `bun run --cwd packages/envoy/internal/dispatch/pmdoc/gen gen` regenerates both the ordinary
 * fixtures and the staged `math-fixtures.json`.
 *
 * For a manual browser session, start `e2e/harness-up.ts` as `e2e/README.md` ("End-to-end tests")
 * starts it for a session against a stack that is already up, with a database of your own.
 * Set `DISPATCH_TEST_CREATE_STAGED=1`; leave `DISPATCH_E2E_SERVER_WEB_DIST` unset for the ordinary
 * dashboard, or set it to the staged dashboard's output path.
 * Apply the harness's printed exports in the shell that runs the spec.
 * From `packages/dispatch`, run
 * `bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 e2e/math-source.e2e.ts --grep "prose edits keep formula bytes"`
 * to leave a stored math document for inspection.
 * For that direct spec command, set `DISPATCH_MATH_PAGE_CREATES=1` only when the dashboard was
 * built with both staged settings; the driver sets this assertion input itself.
 * Open `http://127.0.0.1:<printed port>/auth/_dev/signin?login=alice`, then `/issues/CORE-1/spec`
 * or `/issues/CORE-1/artifact/spec?v=1`.
 * Stop the harness with `kill "$math_harness_pid"` and `wait "$math_harness_pid"`, where
 * `math_harness_pid` is the `$!` saved when starting it.
 * Drop both owned databases after it stops:
 * `dropdb --maintenance-db="$LEGION_TEST_PG_DSN" "$math_database"` and
 * `dropdb --maintenance-db="$LEGION_TEST_PG_DSN" "${math_database}_broker"`, where `math_database`
 * is the name you chose for this harness.
 */
import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { dropDatabase, sqlAt } from "./psql";

const mode = process.argv[2] ?? "";
const specs: Record<string, string[]> = {
  ordinary: ["math-unchanged.e2e.ts", "math-rebuild.e2e.ts", "math-source-rebuild.e2e.ts"],
  source: [
    "math-reference-link.e2e.ts",
    "math-source.e2e.ts",
    "math-keyboard.e2e.ts",
    "math-keyboard-selection.e2e.ts",
  ],
  staged: ["math-render.e2e.ts", "math-load.e2e.ts", "math-box.e2e.ts"],
};
/** The specs the merge base's variant skips: the rebuild of math and the edit of a stored
 *  formula's source are this change's alone, with no base reading of them to compare. */
const headOnly: Record<string, true> = {
  "math-rebuild.e2e.ts": true,
  "math-source-rebuild.e2e.ts": true,
};
if (specs[mode] === undefined)
  throw new Error("usage: bun e2e/math-acceptance.ts ordinary|source|staged");
const server = process.env.LEGION_TEST_PG_DSN;
if (!server) throw new Error("LEGION_TEST_PG_DSN must name the test PostgreSQL server");
if (
  mode === "ordinary" &&
  (!process.env.DISPATCH_MATH_BASE_SERVER_BIN || !process.env.DISPATCH_MATH_BASE_WEB_DIST)
) {
  throw new Error(
    "ordinary requires DISPATCH_MATH_BASE_SERVER_BIN and DISPATCH_MATH_BASE_WEB_DIST built from the unmodified base"
  );
}
if (mode !== "ordinary" && !process.env.DISPATCH_E2E_SERVER_WEB_DIST) {
  throw new Error(
    "source and staged require DISPATCH_E2E_SERVER_WEB_DIST built with both math test settings"
  );
}
const scratch = mode === "ordinary" ? mkdtempSync(join(tmpdir(), "math-baseline-")) : undefined;
const cwd = fileURLToPath(new URL("..", import.meta.url));
const evidence = mkdtempSync(join(tmpdir(), "math-evidence-"));
console.log(`Math acceptance evidence: ${evidence}`);
try {
  for (const variant of mode === "ordinary" ? ["base", "head"] : ["reading", "creating"]) {
    const env: NodeJS.ProcessEnv = { ...process.env };
    for (const name of [
      "PLAYWRIGHT_BASE_URL",
      "PLAYWRIGHT_DATABASE_URL",
      "DISPATCH_E2E_REUSE_SERVERS",
      "DISPATCH_E2E_STACKS",
      "DISPATCH_TEST_CREATE_STAGED",
      "DISPATCH_E2E_SERVER_BIN",
      "DISPATCH_E2E_SERVER_WEB_DIST",
      "DISPATCH_E2E_WEB_DIST",
      "DISPATCH_MATH_BASELINE",
      "DISPATCH_MATH_BASELINE_MODE",
    ])
      delete env[name];
    env.DISPATCH_E2E_TEST_HOOKS = mode === "ordinary" ? "0" : "1";
    if (mode !== "ordinary") env.DISPATCH_TEST_CREATE_STAGED = "1";
    env.DISPATCH_MATH_PAGE_CREATES = variant === "creating" ? "1" : "0";
    if (variant === "creating")
      env.DISPATCH_E2E_SERVER_WEB_DIST = process.env.DISPATCH_E2E_SERVER_WEB_DIST;
    if (scratch) {
      env.DISPATCH_MATH_BASELINE = join(scratch, "base.json");
      env.DISPATCH_MATH_BASELINE_MODE = variant;
    }
    if (variant === "base") {
      env.DISPATCH_E2E_SERVER_BIN = process.env.DISPATCH_MATH_BASE_SERVER_BIN;
      env.DISPATCH_E2E_SERVER_WEB_DIST = process.env.DISPATCH_MATH_BASE_WEB_DIST;
    }
    // Each spec gets a database of its own: a server with no test hooks answers the listener's
    // roster from the database's stored answer while it is fresh (readRouteRoster), so a second
    // server on the first one's database would list the first run's sessions, not this run's.
    for (const spec of specs[mode].filter((name) => variant !== "base" || !headOnly[name])) {
      const database = `math_release_${randomUUID().replaceAll("-", "_")}`;
      const url = new URL(server);
      url.pathname = `/${database}`;
      env.DATABASE_URL = url.href;
      await sqlAt(server, [`create database ${database}`]);
      try {
        const child = spawn(
          "bunx",
          [
            "playwright",
            "test",
            "--config",
            "e2e/playwright.config.ts",
            "--project=chromium",
            "--workers=1",
            "--retries=0",
            "--trace=on",
            `--output=${join(evidence, `${variant}-${spec}`)}`,
            `e2e/${spec}`,
          ],
          { cwd, env, stdio: "inherit" }
        );
        const finished = Promise.withResolvers<number>();
        child.once("error", finished.reject);
        child.once("exit", (code) => finished.resolve(code ?? 1));
        const code = await finished.promise;
        if (code !== 0) process.exitCode = code;
      } finally {
        try {
          await dropDatabase(server, `${database}_broker`);
        } finally {
          await dropDatabase(server, database);
        }
      }
      if (process.exitCode) break;
    }
    if (process.exitCode) break;
  }
} finally {
  if (scratch) rmSync(scratch, { recursive: true, force: true });
}
