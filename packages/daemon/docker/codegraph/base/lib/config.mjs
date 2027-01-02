// The configuration baked into the image beside the tool: the production bucket pair by region and the baked copy of
// v1/sources.json. CODEGRAPH_BASE_CONFIG names another file and CODEGRAPH_BASES_BUCKETS ("us-west1=a,us-central1=b")
// replaces the pair; both are for tests and measurement Jobs (the warm-ups run with a stripped environment).
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const REGIONS = ["us-west1", "us-central1"];

export function loadConfig(env = process.env) {
  const file =
    env.CODEGRAPH_BASE_CONFIG ||
    path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "config.json");
  const config = JSON.parse(fs.readFileSync(file, "utf8"));
  if (env.CODEGRAPH_BASES_BUCKETS) config.buckets = parseBuckets(env.CODEGRAPH_BASES_BUCKETS);
  if (!config.buckets || !config.sources || !Array.isArray(config.sources.sources))
    throw Object.assign(new Error("the configuration needs buckets and sources"), {
      code: "config-incomplete",
    });
  return config;
}

export function parseBuckets(text) {
  const buckets = {};
  for (const pair of text.split(",").filter(Boolean)) {
    const [region, bucket] = pair.split("=");
    if (!region || !bucket)
      throw new Error(`bucket pair ${text}: use us-west1=<bucket>,us-central1=<bucket>`);
    buckets[region.trim()] = bucket.trim();
  }
  return buckets;
}

// The buckets in the order to read them: the pod's own region first, then the other; every one when unknown.
export function bucketOrder(buckets, region) {
  const regions = Object.keys(buckets);
  const ordered =
    region && regions.includes(region) ? [region, ...regions.filter((r) => r !== region)] : regions;
  return ordered.map((r) => ({ region: r, bucket: buckets[r] }));
}
