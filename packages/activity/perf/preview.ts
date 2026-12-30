import assert from "node:assert/strict";
import { join } from "node:path";
import { apiRoutes } from "../shared/page-markers";
import { timelineSchema } from "../shared/timeline";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import {
  fixtureIssues,
  largeQuery,
  missingQuery,
  timelineRead,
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
/** The elapsed HTTP timings of one Timeline API read. */
export interface PreviewRead {
  url: string;
  scenario: "indexed" | "scan control";
  headersMs: number;
  bodyMs: number;
}

/** Names each invalid scenario or indexed read whose body exceeds the preview budget. */
export function judgeReads(reads: PreviewRead[]): string[] {
  const failures: string[] = [];
  for (const { url, scenario, bodyMs } of reads) {
    if (scenario !== "indexed" && scenario !== "scan control") {
      failures.push(`GET ${url}: missing or invalid read scenario`);
    } else if (scenario === "indexed" && bodyMs > timelineBudgetMs) {
      failures.push(
        `GET ${url} (${scenario}): ${bodyMs.toFixed(1)} ms exceeds ${timelineBudgetMs} ms`
      );
    }
  }
  return failures;
}

/** Checks the preview receipt independently of the endpoint that produces it. */
export function verifyPreviewReceipt(body: unknown, revision: string, caller: string) {
  assert.ok(body !== null && typeof body === "object", "Expected a preview receipt");
  const receipt = body as {
    revision?: unknown;
    caller?: unknown;
    started?: unknown;
    load1?: unknown;
  };
  assert.equal(receipt.revision, revision);
  assert.equal(receipt.caller, caller);
  assert.ok(
    typeof receipt.started === "string" && receipt.started.length > 0,
    "Expected started in the preview receipt"
  );
  assert.ok(Number.isFinite(receipt.load1), "Expected finite load1 in the preview receipt");
}
const networkTimeoutMs = 2_000;

async function request(
  now: () => number,
  url: URL,
  identity?: string,
  scenario: PreviewRead["scenario"] | "verification" = "verification"
) {
  const started = now();
  let status: number | undefined;
  try {
    const response = await fetch(url, {
      headers: identity === undefined ? undefined : { [callerHeader]: identity },
      signal: AbortSignal.timeout(networkTimeoutMs),
    });
    status = response.status;
    const headersMs = now() - started;
    const body = Buffer.from(await response.arrayBuffer());
    const ended = now();
    const bodyMs = ended - started;
    console.log(
      `[${started.toFixed(1)}–${ended.toFixed(1)} ms] GET ${url.href} (${scenario}): HTTP ${status}, headers ${headersMs.toFixed(1)} ms, body complete ${bodyMs.toFixed(1)} ms, ${body.byteLength} bytes`
    );
    return { response, body, headersMs, bodyMs };
  } catch (cause) {
    const ended = now();
    const phase =
      status === undefined ? "before response headers" : `while reading the HTTP ${status} body`;
    throw new Error(
      `[${started.toFixed(1)}–${ended.toFixed(1)} ms] GET ${url.href} (${scenario}) failed ${phase} after ${(ended - started).toFixed(1)} ms (network timeout ${networkTimeoutMs} ms)`,
      { cause }
    );
  }
}

async function readTimeline(
  base: URL,
  now: () => number,
  reads: PreviewRead[],
  query: string,
  scenario: PreviewRead["scenario"] = "indexed"
) {
  const url = new URL(timelineRead(query), base);
  const { response, body, headersMs, bodyMs } = await request(now, url, caller, scenario);
  const text = body.toString();
  assert.equal(response.status, 200, `${url.href}: ${text.slice(0, 500)}`);
  reads.push({ url: url.href, scenario, headersMs, bodyMs });
  return timelineSchema.parse(JSON.parse(text));
}

async function assertDenied(base: URL, now: () => number, path: string) {
  const { response, body } = await request(now, new URL(path, base));
  assert.equal(response.status, 401, `A request without identity reached ${path}`);
  assert.equal(JSON.parse(body.toString()).error?.code, "identity_required", path);
  assert.equal(response.headers.get("cache-control"), "no-store", path);
}

async function verifyAssets(base: URL, now: () => number, artifact: string) {
  const web = join(artifact, "web");
  const page = new URL(timelineFirstRead.path, base);
  const { response, body } = await request(now, page, caller);
  assert.equal(response.status, 200);
  assert.match(response.headers.get("content-type") ?? "", /^text\/html\b/i);
  const firstRead = await verifyPageAnswer(
    body.toString(),
    await Bun.file(join(web, "index.html")).text(),
    timelineFirstRead,
    page
  );
  console.log(
    `The HTML answer for ${page.pathname} is the built index.html with one script first in its head, which starts the page's first read ${firstRead}`
  );
  await assertDenied(base, now, page.pathname);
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
    const { response: asset, body: bytes } = await request(now, url, caller);
    assert.equal(asset.status, 200, path);
    if (path.endsWith(".js"))
      assert.match(asset.headers.get("content-type") ?? "", /javascript\b/i, path);
    if (path.endsWith(".css"))
      assert.match(asset.headers.get("content-type") ?? "", /^text\/css\b/i, path);
    assert.ok(
      bytes.equals(Buffer.from(await Bun.file(join(web, path)).arrayBuffer())),
      `${path} does not match the built file`
    );
    await assertDenied(base, now, url.pathname);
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

if (import.meta.main) {
  const artifact = artifactDirectory();
  const reads: PreviewRead[] = [];
  await withFixture(async (fixture) => {
    await verifyProjectPlan(
      fixture,
      process.env.ACTIVITY_PERF_DROP_PROJECT_INDEX === "1",
      async (mutant) => {
        await withServer(artifact, mutant, async (base, now) => {
          console.log(
            "Artifact scan control: check correctness without the project index before checking the query plan"
          );
          verifyLarge(await readTimeline(base, now, reads, largeQuery, "scan control"), mutant);
          console.log(
            "Artifact scan control: same Timeline totals and receipt without the project index"
          );
        });
      }
    );
    await withServer(artifact, fixture, async (base, now) => {
      for (const path of [apiRoutes.preview, timelineRead(largeQuery), timelineFirstRead.path])
        await assertDenied(base, now, path);
      for (const identity of [caller, "fixture-caller:other_42"]) {
        const { response, body } = await request(now, new URL(apiRoutes.preview, base), identity);
        assert.equal(response.status, 200);
        assert.equal(response.headers.get("cache-control"), "no-store");
        verifyPreviewReceipt(JSON.parse(body.toString()), revision, identity);
      }
      verifyLarge(await readTimeline(base, now, reads, largeQuery), fixture);
      verifyMissing(await readTimeline(base, now, reads, missingQuery), fixture);
      const nearby = await readTimeline(base, now, reads, "root=DEMO-999998&hours=24");
      assert.deepEqual(nearby.receipt.scope, { kind: "roots", roots: ["DEMO-999998"] });
      assert.equal(nearby.totals.issues, 1);
      assert.equal(nearby.totals.sessions, 1);
      assert.equal(nearby.issues.rows[0]?.key, "DEMO-999998");
      // One root takes `root`; each further root takes `related`.
      const pair = await readTimeline(
        base,
        now,
        reads,
        "root=PERF-1000&related=PERF-1001&hours=168"
      );
      assert.deepEqual(pair.receipt.scope, { kind: "roots", roots: ["PERF-1000", "PERF-1001"] });
      assert.equal(pair.totals.issues, 2);
      // Session 0 belongs to both, and counts once.
      const [first, second] = fixtureIssues;
      assert.equal(pair.totals.sessions, (first?.sessions ?? 0) + (second?.sessions ?? 0) - 1);
      await assertDenied(base, now, timelineRead(largeQuery));
      await verifyAssets(base, now, artifact);
    });
  });
  assert.deepEqual(judgeReads(reads), [], "Timeline API reads over the read budget");
}
