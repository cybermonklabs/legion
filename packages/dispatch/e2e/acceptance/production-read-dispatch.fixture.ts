import { createHash } from "node:crypto";
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureRoute } from "./production-route.fixture";

const env = process.env;
const { DISPATCH_CHECK_DIR: dir, FIXTURE_CLOCK_FILE: clock } = env;
if (!dir || !clock) throw new Error("the Dispatch fixture has no run directory or clock file");
const at = Number(readFileSync(clock, "utf8"));
const [command, ...args] = process.argv.slice(2);
if (
  env.DISPATCH_URL !== fixtureRoute.origin ||
  ["DISPATCH_CHECK_BEARER", "DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "DATABASE_URL"].some(
    (name) => env[name] !== undefined
  )
) {
  process.exit(90);
}
const arg = (name: string) => args[args.indexOf(name) + 1];
if (command === "artifact" || command === "doc-read") {
  if (arg("--issue") !== "SDCHECK-3") process.exit(91);
}
const uploadedSlug =
  command === "artifact" && env.FIXTURE_UNCONFIRMED_UPLOAD !== "1"
    ? arg("--name").replace(".", "-")
    : undefined;
const uploadedRef = uploadedSlug ? `dispatch://SDCHECK-3/artifact/${uploadedSlug}` : undefined;
appendFileSync(
  join(dir, "calls.jsonl"),
  `${JSON.stringify({
    command,
    args,
    at,
    publishedRef: uploadedRef && `${uploadedRef}@v1`,
  })}\n`
);
const sha256 = (bytes: string) => createHash("sha256").update(bytes).digest("hex");

switch (command) {
  case "artifact": {
    const name = arg("--name");
    if (!uploadedSlug || !uploadedRef) process.exit(97);
    console.log(`Uploaded ${name} as version 1, (artifact slug ${uploadedSlug}; ${uploadedRef})`);
    break;
  }
  case "send-to-agent":
    if (arg("--delivery") !== "btw" || !readFileSync(arg("--body-file"), "utf8")) process.exit(92);
    if (env.FIXTURE_DROP_SEND === "1") process.exit(98);
    if (env.FIXTURE_UNCONFIRMED_SEND === "1") {
      writeFileSync(join(dir, "delivered"), "yes");
      process.exit(98);
    }
    console.log(`sent to session ${arg("--session")}; queued`);
    break;
  case "doc-read": {
    if (arg("--version") !== "1") process.exit(93);
    if (env.FIXTURE_STALL_AT && at >= Number(env.FIXTURE_STALL_AT)) {
      await Bun.sleep(12_000);
      process.exit(96);
    }
    writeFileSync(clock, String(at + Number(env.FIXTURE_POLL_COST ?? 0)));
    if (at >= Number(env.FIXTURE_ERROR_AT ?? Infinity)) {
      console.error("transport refused; secret=private-sentinel");
      process.exit(94);
    }
    const slug = arg("--artifact");
    const stem = slug.replace(/-doc-updates-output-json$/u, "");
    const attempt = Number(stem.split("-").at(-1));
    const response = JSON.parse(env.FIXTURE_RECEIPTS ?? "{}")[attempt];
    if (!response || at < (response.availableAt ?? 0)) {
      console.log(`document "${slug}" not found by slug`);
      process.exit(1);
    }
    if (env.FIXTURE_ORPHAN_AT_LOOKUP && env.FIXTURE_ADD_CAPTURE_AT_LOOKUP) {
      writeFileSync(
        join(dir, "orphan-at-lookup"),
        String(existsSync(join(dir, env.FIXTURE_ORPHAN_AT_LOOKUP)))
      );
      writeFileSync(join(dir, env.FIXTURE_ADD_CAPTURE_AT_LOOKUP), "late orphan", { mode: 0o600 });
    }
    const raw = response.psqlStatus === 0 ? (response.stdout ?? "fixture stdout bytes\n") : "";
    const body = JSON.stringify({
      schema: 1,
      runId: "2ec1e6fd-e4e7-49cf-acbd-46a33fcd3c2d",
      readOrigin: fixtureRoute.origin,
      requestRef: `dispatch://SDCHECK-3/artifact/${stem}-doc-updates-read-sql@v1`,
      outputRef: `dispatch://SDCHECK-3/artifact/${slug}@v1`,
      sqlSha256:
        response.sqlSha256 ??
        sha256(readFileSync(join(dir, `${stem}-doc-updates-read.sql`), "utf8")),
      psqlStatus: response.psqlStatus,
      stdoutBytes: Buffer.byteLength(raw),
      stdoutSha256: sha256(raw),
      stdoutBase64: Buffer.from(raw).toString("base64"),
      retry: response.retry,
    });
    console.log(
      `File ${stem}-doc-updates-output.json: published, version 1, ${Buffer.byteLength(body)} bytes.`
    );
    console.log(`Content: sha256:${sha256(body)}\n\n${body}`);
    break;
  }
  default:
    process.exit(95);
}
