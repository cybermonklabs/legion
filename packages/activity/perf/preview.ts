import assert from "node:assert/strict";
import { join } from "node:path";
import { timelineSchema } from "../shared/timeline";
import { largeQuery, missingQuery, verifyLarge, verifyMissing } from "./expectations";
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
  if (scenario === "indexed") {
    assert.ok(
      elapsed <= timelineBudgetMs,
      `GET ${url.href}: ${elapsed.toFixed(1)} ms exceeds ${timelineBudgetMs} ms`
    );
  }
  return timelineSchema.parse(JSON.parse(text));
}

async function assertDenied(base: URL, path: string) {
  const { response, body } = await request(new URL(path, base));
  assert.equal(response.status, 401, `A request without identity reached ${path}`);
  assert.equal(JSON.parse(body.toString()).error?.code, "identity_required", path);
  assert.equal(response.headers.get("cache-control"), "no-store", path);
}

async function verifyAssets(base: URL, artifact: string) {
  const { response, body } = await request(new URL("/timeline", base), caller);
  assert.equal(response.status, 200);
  assert.match(response.headers.get("content-type") ?? "", /^text\/html\b/i);
  const html = body.toString();
  assert.equal(html, await Bun.file(join(artifact, "web", "index.html")).text());
  const scripts: string[] = [];
  const styles: string[] = [];
  await new HTMLRewriter()
    .on("script[src]", {
      element(element) {
        const source = element.getAttribute("src");
        assert.ok(source, "The script reference must not be empty.");
        scripts.push(source);
      },
    })
    .on('link[rel="stylesheet"][href]', {
      element(element) {
        const source = element.getAttribute("href");
        assert.ok(source, "The stylesheet reference must not be empty.");
        styles.push(source);
      },
    })
    .transform(new Response(html))
    .text();
  for (const [paths, mime] of [
    [scripts, /javascript\b/i],
    [styles, /^text\/css\b/i],
  ] as const) {
    assert.ok(paths.length > 0, `The built HTML references no ${mime} assets`);
    for (const path of paths) {
      const url = new URL(path, base);
      assert.equal(url.origin, base.origin, path);
      const { response: asset, body: bytes } = await request(url, caller);
      assert.equal(asset.status, 200, path);
      assert.match(asset.headers.get("content-type") ?? "", mime, path);
      assert.ok(
        bytes.equals(
          Buffer.from(await Bun.file(join(artifact, "web", url.pathname)).arrayBuffer())
        ),
        `${path} does not match the built asset`
      );
      await assertDenied(base, url.pathname);
    }
  }
  await assertDenied(base, "/timeline");
  console.log(
    `Identity and bytes verified for the HTML and ${scripts.length} script / ${styles.length} stylesheet entries`
  );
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
    const pair = await readTimeline(base, "root=LINUX-1000&related=LINUX-1001&hours=168");
    assert.deepEqual(pair.receipt.scope, { kind: "roots", roots: ["LINUX-1000", "LINUX-1001"] });
    assert.equal(pair.totals.issues, 2);
    assert.equal(pair.totals.sessions, 304);
    await assertDenied(base, `/api/timeline?${largeQuery}`);
    await verifyAssets(base, artifact);
  });
});
