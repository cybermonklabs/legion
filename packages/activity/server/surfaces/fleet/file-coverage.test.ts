import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { appendFile, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { hostname, tmpdir } from "node:os";
import { join } from "node:path";
import { verifyLocalFile } from "./file-coverage";

const first = '{"type":"session"}\n';
const last = '{"type":"message"}';

test("only a file that still ends with the imported last line extends the check past the cut", async () => {
  const root = await mkdtemp(join(tmpdir(), "fleet-file-proof-"));
  const other = await mkdtemp(join(tmpdir(), "fleet-file-control-"));
  try {
    const path = join(root, "session.jsonl");
    const otherPath = join(other, "session.jsonl");
    await writeFile(path, `${first}${last}\n`);
    await writeFile(otherPath, `${first}${last}\n`);
    const tail = {
      path,
      offset: Buffer.byteLength(first),
      length: Buffer.byteLength(last),
      sha256: createHash("sha256").update(last).digest("hex"),
    };
    const options = { roots: [root], host: hostname(), signal: AbortSignal.timeout(3_000) };
    const before = Date.now();
    expect(await verifyLocalFile(tail, options)).toBeGreaterThanOrEqual(before);
    expect(await verifyLocalFile({ ...tail, path: otherPath }, options)).toBeNull();
    await symlink(otherPath, join(root, "escape.jsonl"));
    expect(
      await verifyLocalFile({ ...tail, path: join(root, "escape.jsonl") }, options)
    ).toBeNull();
    expect(await verifyLocalFile({ ...tail, sha256: "b".repeat(64) }, options)).toBeNull();
    expect(
      await verifyLocalFile(
        { ...tail, path: otherPath },
        { ...options, roots: [other], host: "not-this-host" }
      )
    ).toBeNull();
    await writeFile(path, `${first}${last.replace("message", "refresh")}\n`);
    expect(await verifyLocalFile(tail, options)).toBeNull();
    await writeFile(path, `${first}${last}\n`);
    await appendFile(path, '{"type":"tool"}\n');
    expect(await verifyLocalFile(tail, options)).toBeNull();
    await writeFile(path, `${first}${last}`);
    expect(await verifyLocalFile(tail, options)).toBeNull();
  } finally {
    await rm(root, { recursive: true });
    await rm(other, { recursive: true });
  }
});
