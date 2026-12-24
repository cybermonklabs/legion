import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { hostname, tmpdir } from "node:os";
import { join } from "node:path";
import { verifyLocalFile } from "./file-coverage";

const saved = '{"type":"message"}\n';
const changed = '{"type":"refresh"}\n';

test("only an exact local receipt extends the file check past the observation cut", async () => {
  const root = await mkdtemp(join(tmpdir(), "fleet-file-proof-"));
  const other = await mkdtemp(join(tmpdir(), "fleet-file-control-"));
  try {
    const path = join(root, "session.jsonl");
    const otherPath = join(other, "session.jsonl");
    await writeFile(path, saved);
    await writeFile(otherPath, saved);
    const receipt = { path, bytes: Buffer.byteLength(saved), digest: createHash("sha256").update(saved).digest("hex") };
    const options = { roots: [root], host: hostname(), signal: AbortSignal.timeout(3_000) };
    const before = Date.now();
    expect(await verifyLocalFile(receipt, options)).toBeGreaterThanOrEqual(before);
    expect(await verifyLocalFile({ ...receipt, path: otherPath }, options)).toBeNull();
    await symlink(otherPath, join(root, "escape.jsonl"));
    expect(await verifyLocalFile({ ...receipt, path: join(root, "escape.jsonl") }, options)).toBeNull();
    expect(Buffer.byteLength(changed)).toBe(receipt.bytes);
    await writeFile(path, changed);
    expect(await verifyLocalFile(receipt, options)).toBeNull();
    await writeFile(path, `${saved}${changed}`);
    expect(await verifyLocalFile(receipt, options)).toBeNull();
    expect(await verifyLocalFile({ ...receipt, path: otherPath }, { ...options, roots: [other], host: "not-this-host" })).toBeNull();
  } finally {
    await rm(root, { recursive: true });
    await rm(other, { recursive: true });
  }
});
