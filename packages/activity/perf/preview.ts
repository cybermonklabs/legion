// The API read budget of the built artifact: identity on every built file, the served revision,
// the large Timeline read within 300 ms, the wrong-scope control, the project-index
// plan control, and one listening server with its writer in refresh mode. It measures the API
// read only, not the page's speed; perf/hosted.ts measures the page on a running preview.
import assert from "node:assert/strict";
import { join } from "node:path";
import { timelineSchema } from "../shared/timeline";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import {
  fixtureIssues,
  largeQuery,
  missingQuery,
  verifyLarge,
  verifyMissing,
} from "./expectations";
import { verifyPageAnswer } from "./page-answer";
import { verifyProjectPlan } from "./query-plan";
import {
  artifactDirectory,
  caller,
  callerHeader,
  revision,
  withFixture,
  withServer,
} from "./support";

const timelineBudgetMs = 300;
// Reads over the budget, asserted after every other check has run.
const slowReads: string[] = [];
const networkTimeoutMs = 2_000;

async function request(url: URL, identity?: string) {
  const started = performance.now();
  let status: number | undefined;
  try {
    const response = await fetch(url, {
      headers: identity === undefined ? undefined : { [callerHeader]: identity },
      signal: AbortSignal.timeout(networkTimeoutMs),
    });
    status = response.status;
    const headersMs = performance.now() - started;
    const body = Buffer.from(await response.arrayBuffer());
    const elapsed = performance.now() - started;
    console.log(
      `GET ${url.href}: HTTP ${status}, headers ${headersMs.toFixed(1)} ms, body complete ${elapsed.toFixed(1)} ms, ${body.byteLength} bytes`
    );
    return { response, body, elapsed };
  } catch (cause) {
    const elapsed = (performance.now() - started).toFixed(1);
    const phase =
      status === undefined ? "before response headers" : `while reading the HTTP ${status} body`;
    throw new Error(
      `GET ${url.href} failed ${phase} after ${elapsed} ms (network timeout ${networkTimeoutMs} ms)`,
      { cause }
    );
  }
}

async function readTimeline(
  base: URL,
  query: string,
  scenario: "indexed" | "scan control" = "indexed"
) {
  const url = new URL(`/api/timeline?${query}`, base);
  const { response, body, elapsed } = await request(url, caller);
  const text = body.toString();
  assert.equal(response.status, 200, `${url.href}: ${text.slice(0, 500)}`);
  if (scenario === "indexed" && elapsed > timelineBudgetMs)
    slowReads.push(`GET ${url.href}: ${elapsed.toFixed(1)} ms exceeds ${timelineBudgetMs} ms`);
  return timelineSchema.parse(JSON.parse(text));
}

async function assertDenied(base: URL, path: string) {
  const { response, body } = await request(new URL(path, base));
  assert.equal(response.status, 401, `A request without identity reached ${path}`);
  assert.equal(JSON.parse(body.toString()).error?.code, "identity_required", path);
  assert.equal(response.headers.get("cache-control"), "no-store", path);
}

async function verifyAssets(base: URL, artifact: string) {
  const web = join(artifact, "web");
  const { response, body } = await request(new URL("/timeline", base), caller);
  assert.equal(response.status, 200);
  assert.match(response.headers.get("content-type") ?? "", /^text\/html\b/i);
  const firstRead = verifyPageAnswer(
    body.toString(),
    await Bun.file(join(web, "index.html")).text(),
    timelineFirstRead,
    new URL("/timeline", base)
  );
  console.log(
    `The HTML answer for /timeline is the built index.html with one script first in its head, which starts the page's first read ${firstRead}`
  );
  await assertDenied(base, "/timeline");
  // Every file the artifact ships, the lazily loaded chunks included, is served with its bytes
  // to a caller and refused without one. Bazel's runfiles are links, so the scan follows them.
  const files = [
    ...new Bun.Glob("**/*").scanSync({ cwd: web, onlyFiles: true, followSymlinks: true }),
  ]
    .filter((path) => path !== "index.html")
    .sort();
  assert.ok(
    files.some((path) => path.endsWith(".js")) && files.some((path) => path.endsWith(".css")),
    "The artifact ships no JavaScript or no CSS"
  );
  for (const path of files) {
    const url = new URL(`/${path}`, base);
    const { response: asset, body: bytes } = await request(url, caller);
    assert.equal(asset.status, 200, path);
    if (path.endsWith(".js"))
      assert.match(asset.headers.get("content-type") ?? "", /javascript\b/i, path);
    if (path.endsWith(".css"))
      assert.match(asset.headers.get("content-type") ?? "", /^text\/css\b/i, path);
    assert.ok(
      bytes.equals(Buffer.from(await Bun.file(join(web, path)).arrayBuffer())),
      `${path} does not match the built file`
    );
    await assertDenied(base, url.pathname);
  }
  // Every file the page can load, its lazily loaded chunks included, must be in the artifact.
  // Follow the references from the HTML through each script and stylesheet, so a chunk that
  // packaging dropped from the artifact fails here even though the artifact cannot list it.
  const shipped = new Set(files);
  const pending = [...references(body.toString(), "")];
  const reached = new Set<string>();
  while (pending.length > 0) {
    const path = pending.pop() as string;
    if (reached.has(path)) continue;
    reached.add(path);
    assert.ok(shipped.has(path), `The page references ${path}, which the artifact does not ship`);
    if (/\.(js|css)$/.test(path))
      pending.push(...references(await Bun.file(join(web, path)).text(), path));
  }
  assert.ok(
    [...reached].some((path) => path.endsWith(".js")),
    "The page references no script"
  );
  console.log(
    `Identity and bytes verified for the HTML and ${files.length} other built files; the page references ${reached.size} of them, each shipped`
  );
}

/**
 * Paths of the built files that `text` (HTML, JavaScript or CSS at `from`) refers to. "./x.js" and
 * "../x.js" are relative to the file that names them. "assets/x.js" is relative to the site: Vite
 * writes the chunks a lazy import preloads (its `__vite__mapDeps` list) that way and loads them
 * from its base URL, so the same text inside `assets/index.js` still means `assets/x.js`.
 */
function references(text: string, from: string): string[] {
  const found: string[] = [];
  const pattern = /["'`(]((?:\.{1,2}\/|\/assets\/|assets\/)[\w.-]+\.(?:js|css))["'`)]/g;
  for (const [, reference] of text.matchAll(pattern)) {
    const relativeTo = (reference as string).startsWith("assets/") ? "" : from;
    const resolved = new URL(
      reference as string,
      new URL(relativeTo || "index.html", "http://web/")
    );
    const path = resolved.pathname.replace(/^\//, "");
    // Vite writes every built script and stylesheet under assets/.
    if (resolved.host === "web" && path.startsWith("assets/")) found.push(path);
  }
  return found;
}

const artifact = artifactDirectory();
await withFixture(async (fixture) => {
  await verifyProjectPlan(
    fixture,
    process.env.ACTIVITY_PERF_DROP_PROJECT_INDEX === "1",
    async (mutant) => {
      await withServer(artifact, mutant, async (base) => {
        console.log(
          "Artifact scan control: check correctness without the project index before checking the query plan"
        );
        verifyLarge(await readTimeline(base, largeQuery, "scan control"), mutant);
        console.log(
          "Artifact scan control: same Timeline totals and receipt without the project index"
        );
      });
    }
  );
  await withServer(artifact, fixture, async (base) => {
    for (const path of ["/api/preview", `/api/timeline?${largeQuery}`, "/timeline"])
      await assertDenied(base, path);
    for (const identity of [caller, "fixture-caller:other_42"]) {
      const { response, body } = await request(new URL("/api/preview", base), identity);
      assert.equal(response.status, 200);
      assert.equal(response.headers.get("cache-control"), "no-store");
      assert.deepEqual(JSON.parse(body.toString()), { revision, caller: identity });
    }
    verifyLarge(await readTimeline(base, largeQuery), fixture);
    verifyMissing(await readTimeline(base, missingQuery), fixture);
    const nearby = await readTimeline(base, "root=DEMO-999998&hours=24");
    assert.deepEqual(nearby.receipt.scope, { kind: "roots", roots: ["DEMO-999998"] });
    assert.equal(nearby.totals.issues, 1);
    assert.equal(nearby.totals.sessions, 1);
    assert.equal(nearby.issues.rows[0]?.key, "DEMO-999998");
    // One root takes `root`; each further root takes `related`.
    const pair = await readTimeline(base, "root=PERF-1000&related=PERF-1001&hours=168");
    assert.deepEqual(pair.receipt.scope, { kind: "roots", roots: ["PERF-1000", "PERF-1001"] });
    assert.equal(pair.totals.issues, 2);
    // Session 0 belongs to both, and counts once.
    const [first, second] = fixtureIssues;
    assert.equal(pair.totals.sessions, (first?.sessions ?? 0) + (second?.sessions ?? 0) - 1);
    await assertDenied(base, `/api/timeline?${largeQuery}`);
    await verifyAssets(base, artifact);
  });
});
assert.deepEqual(slowReads, [], "Timeline API reads over the read budget");
