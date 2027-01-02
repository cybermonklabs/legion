// The file:// backend: GCS's object semantics on a directory, for tests and for measurement Jobs before the buckets
// exist. Each generation of an object is a file <dir>/<bucket>/objects/<name>/<generation>; the live object is its
// highest generation. Generations come from one counter per bucket, and every write holds the bucket's lock, so a
// precondition is checked and the write made as one step, as GCS does.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { digestBytes, digestFile } from "./digest.mjs";
import { PreconditionFailed } from "./errors.mjs";

const LOCK_WAIT_MS = 60_000;
const LOCK_STALE_MS = 120_000;

function sleep(ms) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

export function createFileBackend(root) {
  const bucketDir = (bucket) => {
    if (!/^[a-z0-9][a-z0-9._-]*$/.test(bucket)) throw new Error(`invalid bucket name ${bucket}`);
    return path.join(root, bucket);
  };
  const objectDir = (bucket, name) => {
    if (
      !name ||
      name.startsWith("/") ||
      name.split("/").some((part) => part === "" || part === "." || part === "..")
    )
      throw new Error(`invalid object name ${name}`);
    return path.join(bucketDir(bucket), "objects", name);
  };
  const generations = (bucket, name) => {
    try {
      return fs
        .readdirSync(objectDir(bucket, name))
        .filter((entry) => /^[0-9]+$/.test(entry))
        .map(Number)
        .sort((a, b) => a - b);
    } catch (error) {
      if (error.code === "ENOENT" || error.code === "ENOTDIR") return [];
      throw error;
    }
  };
  const live = (bucket, name) => generations(bucket, name).at(-1) ?? 0;
  const versionPath = (bucket, name, generation) =>
    path.join(objectDir(bucket, name), String(generation));

  function withLock(bucket, fn) {
    const dir = bucketDir(bucket);
    fs.mkdirSync(dir, { recursive: true });
    const lock = path.join(dir, ".lock");
    const deadline = Date.now() + LOCK_WAIT_MS;
    for (;;) {
      try {
        fs.mkdirSync(lock);
        break;
      } catch (error) {
        if (error.code !== "EEXIST") throw error;
        try {
          if (Date.now() - fs.statSync(lock).mtimeMs > LOCK_STALE_MS) fs.rmdirSync(lock);
        } catch {}
        if (Date.now() > deadline)
          throw new Error(`file backend: bucket ${bucket} stayed locked for ${LOCK_WAIT_MS} ms`);
        sleep(5);
      }
    }
    try {
      return fn();
    } finally {
      fs.rmdirSync(lock);
    }
  }

  function nextGeneration(bucket) {
    const counter = path.join(bucketDir(bucket), ".generation");
    let last = 0;
    try {
      last = Number(fs.readFileSync(counter, "utf8")) || 0;
    } catch {}
    // Like GCS, generations are large and increasing; microseconds since the epoch, never repeated.
    const next = Math.max(last + 1, Date.now() * 1000);
    fs.writeFileSync(counter, String(next));
    return next;
  }

  // Each generation's size and CRC32C, written beside it when it is written, so a stat never reads the object.
  function describe(bucket, name, generation) {
    const meta = JSON.parse(
      fs.readFileSync(`${versionPath(bucket, name, generation)}.meta`, "utf8")
    );
    return { generation, size: meta.size, crc32c: meta.crc32c };
  }

  return {
    kind: "file",
    root,
    async stat(bucket, name, { generation } = {}) {
      const want = generation ?? live(bucket, name);
      if (!want || !fs.existsSync(versionPath(bucket, name, want))) return null;
      try {
        return describe(bucket, name, want);
      } catch (error) {
        if (error.code === "ENOENT" || error.code === "ENOTDIR") return null;
        throw error;
      }
    },
    async read(bucket, name, { generation } = {}) {
      const want = generation ?? live(bucket, name);
      if (!want) return null;
      try {
        return { data: fs.readFileSync(versionPath(bucket, name, want)), generation: want };
      } catch (error) {
        if (error.code === "ENOENT" || error.code === "ENOTDIR") return null;
        throw error;
      }
    },
    async download(bucket, name, generation, dest) {
      const source = versionPath(bucket, name, generation);
      const hash = crypto.createHash("sha256");
      let size = 0;
      await new Promise((resolve, reject) => {
        const input = fs.createReadStream(source);
        const output = fs.createWriteStream(dest, { mode: 0o600 });
        input.on("data", (chunk) => {
          hash.update(chunk);
          size += chunk.length;
        });
        input.on("error", reject);
        output.on("error", reject);
        output.on("finish", resolve);
        input.pipe(output);
      });
      return { size, sha256: hash.digest("hex") };
    },
    async upload(bucket, name, source, { ifGenerationMatch } = {}) {
      const dir = objectDir(bucket, name);
      const digest = source.file ? digestFile(source.file) : digestBytes(source.data);
      return withLock(bucket, () => {
        if (ifGenerationMatch !== undefined && live(bucket, name) !== Number(ifGenerationMatch))
          throw new PreconditionFailed(bucket, name, ifGenerationMatch);
        fs.mkdirSync(dir, { recursive: true });
        const generation = nextGeneration(bucket);
        const tmp = path.join(dir, `.${generation}.tmp`);
        if (source.file) fs.copyFileSync(source.file, tmp, fs.constants.COPYFILE_FICLONE);
        else fs.writeFileSync(tmp, source.data);
        fs.chmodSync(tmp, 0o444);
        fs.writeFileSync(
          `${versionPath(bucket, name, generation)}.meta`,
          JSON.stringify({ size: digest.size, crc32c: digest.crc32c })
        );
        fs.renameSync(tmp, versionPath(bucket, name, generation));
        return describe(bucket, name, generation);
      });
    },
    async remove(bucket, name, { generation } = {}) {
      withLock(bucket, () => {
        const want = generation ?? live(bucket, name);
        if (!want) return;
        fs.rmSync(versionPath(bucket, name, want), { force: true });
        fs.rmSync(`${versionPath(bucket, name, want)}.meta`, { force: true });
      });
    },
  };
}
