// The build namespace's own metadata identity uploads results; no GitHub credential enters the Job.
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
const [file, object] = process.argv.slice(2);
const bucket = process.env.FOUNDATION_RESULT_BUCKET;
const prefix = process.env.FOUNDATION_RESULT_PREFIX?.replace(/\/+$/, "");
if (!file || !bucket || !prefix || !object?.startsWith(`${prefix}/`)) throw new Error("Provide a file and an object beneath FOUNDATION_RESULT_PREFIX, plus FOUNDATION_RESULT_BUCKET");
const metadata = await fetch(`http://${process.env.GCE_METADATA_HOST ?? "metadata.google.internal"}/computeMetadata/v1/instance/service-accounts/default/token`, { headers: { "Metadata-Flavor": "Google" } });
if (!metadata.ok) throw new Error(`Metadata token request failed: ${metadata.status}`);
const { access_token: token } = await metadata.json();
if (!token) throw new Error("Metadata returned no access token");
const bytes = await readFile(file);
const response = await fetch(`https://storage.googleapis.com/upload/storage/v1/b/${encodeURIComponent(bucket)}/o?uploadType=media&ifGenerationMatch=0&name=${encodeURIComponent(object)}`, { method: "POST", headers: { Authorization: `Bearer ${token}`, "Content-Type": file.endsWith(".json") ? "application/json" : "text/plain" }, body: bytes });
if (!response.ok) throw new Error(`Result upload failed: ${response.status} ${await response.text()}`);
const stored = await response.json();
console.log(`FOUNDATION_STORED ${JSON.stringify({ uri: `gs://${bucket}/${object}`, generation: stored.generation, bytes: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") })}`);
