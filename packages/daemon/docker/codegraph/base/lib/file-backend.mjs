// The file:// backend: GCS's object semantics on a directory, for tests and for measurement Jobs before the buckets
// exist. Each generation of an object is a file <dir>/<bucket>/objects/<name>/<generation>; the live object is its
// highest generation, unless deleting the live version ended it (<name>/.live-ended), which leaves no live object and
// the older generations noncurrent, as a versioned GCS bucket does. Generations come from one counter per bucket, and
// every write holds the bucket's lock, so a precondition is checked and the write made as one step, as GCS does.
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { digestBytes, digestFile } from "./digest.mjs";
import { Diagnostic, PreconditionFailed } from "./errors.mjs";

const LOCK_WAIT_MS = 60_000;
const LOCK_STALE_MS = 120_000;

function sleep(ms) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

// A name the backend refuses: fixed words and a code, never the name, which can come from a record (an index entry)
// and be an absolute path.
function invalid(what, code) {
  return Object.assign(new Error(`invalid ${what}`), { code });
}

export function createFileBackend(root) {
  const bucketDir = (bucket) => {
    if (!/^[a-z0-9][a-z0-9._-]*$/.test(bucket)) throw invalid("bucket name", "invalid-bucket-name");
    return path.join(root, bucket);
  };
  const objectDir = (bucket, name) => {
    if (
      !name ||
      name.startsWith("/") ||
      name.split("/").some((part) => part === "" || part === "." || part === "..")
    )
      throw invalid("object name", "invalid-object-name");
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
  // The generation whose deletion ended the live object of the name in dir, or 0. Every write takes a generation above
  // all before it (nextGeneration), so a live version, when there is one, is the highest generation; once it is
  // deleted, no older generation becomes live again (Cloud Storage keeps noncurrent versions independently of any live
  // version: https://cloud.google.com/storage/docs/object-versioning). A new write is above the ended one, and live.
  const liveEnded = (dir) => {
    try {
      return Number(fs.readFileSync(path.join(dir, ".live-ended"), "utf8")) || 0;
    } catch (error) {
      if (error.code === "ENOENT" || error.code === "ENOTDIR") return 0;
      throw error;
    }
  };
  const liveOf = (held, dir) => {
    const newest = held.at(-1) ?? 0;
    return newest > liveEnded(dir) ? newest : 0;
  };
  const live = (bucket, name) => liveOf(generations(bucket, name), objectDir(bucket, name));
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
          throw new Diagnostic(
            `file backend: bucket ${bucket} stayed locked for ${LOCK_WAIT_MS} ms`
          );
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

  // Each generation's size, CRC32C and creation time (ms), written beside it when it is written, so a stat never reads
  // the object.
  function readMeta(bucket, name, generation) {
    return JSON.parse(fs.readFileSync(`${versionPath(bucket, name, generation)}.meta`, "utf8"));
  }
  function describe(bucket, name, generation) {
    const meta = readMeta(bucket, name, generation);
    return { generation, size: meta.size, crc32c: meta.crc32c };
  }

  // One listed version: describe's fields, its name and its creation time. A version written before the meta held
  // its creation time gives the file's modification time.
  function listed(bucket, name, generation) {
    const meta = readMeta(bucket, name, generation);
    const timeCreated =
      meta.timeCreated ?? fs.statSync(versionPath(bucket, name, generation)).mtimeMs;
    return { name, generation, size: meta.size, crc32c: meta.crc32c, timeCreated };
  }

  return {
    kind: "file",
    root,
    // A read or stat is synchronous, so a signal can end it only before it starts.
    async stat(bucket, name, { generation, signal } = {}) {
      signal?.throwIfAborted();
      const want = generation ?? live(bucket, name);
      if (!want || !fs.existsSync(versionPath(bucket, name, want))) return null;
      try {
        return describe(bucket, name, want);
      } catch (error) {
        if (error.code === "ENOENT" || error.code === "ENOTDIR") return null;
        throw error;
      }
    },
    async read(bucket, name, { generation, signal } = {}) {
      signal?.throwIfAborted();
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
          JSON.stringify({ size: digest.size, crc32c: digest.crc32c, timeCreated: Date.now() })
        );
        fs.renameSync(tmp, versionPath(bucket, name, generation));
        return describe(bucket, name, generation);
      });
    },
    async remove(bucket, name, { generation } = {}) {
      withLock(bucket, () => {
        const current = live(bucket, name);
        const want = generation ?? current;
        if (!want) return;
        // Deleting the live version leaves no live object; the older generations stay, noncurrent.
        if (Number(want) === current) {
          const marker = path.join(objectDir(bucket, name), ".live-ended");
          fs.writeFileSync(`${marker}.tmp`, String(current));
          fs.renameSync(`${marker}.tmp`, marker);
        }
        fs.rmSync(versionPath(bucket, name, want), { force: true });
        fs.rmSync(`${versionPath(bucket, name, want)}.meta`, { force: true });
      });
    },
    // The objects whose names start with prefix, by name and then generation: the live version of each name, or with
    // versions every version. Each is { name, generation, size, crc32c, timeCreated } (ms since the epoch).
    async list(bucket, prefix = "", { versions = false } = {}) {
      const found = [];
      const walk = (dir, name) => {
        let entries;
        try {
          entries = fs.readdirSync(dir, { withFileTypes: true });
        } catch (error) {
          if (error.code === "ENOENT" || error.code === "ENOTDIR") return;
          throw error;
        }
        if (name.startsWith(prefix)) {
          const held = entries
            .filter((entry) => entry.isFile() && /^[0-9]+$/.test(entry.name))
            .map((entry) => Number(entry.name))
            .sort((a, b) => a - b);
          for (const generation of versions ? held : [liveOf(held, dir)].filter(Boolean)) {
            try {
              found.push(listed(bucket, name, generation));
            } catch (error) {
              // Deleted since the directory was read.
              if (error.code !== "ENOENT") throw error;
            }
          }
        }
        for (const entry of entries) {
          if (!entry.isDirectory()) continue;
          const child = name ? `${name}/${entry.name}` : entry.name;
          if (child.startsWith(prefix) || prefix.startsWith(child))
            walk(path.join(dir, entry.name), child);
        }
      };
      walk(path.join(bucketDir(bucket), "objects"), "");
      return found.sort((a, b) =>
        a.name < b.name ? -1 : a.name > b.name ? 1 : a.generation - b.generation
      );
    },
  };
}
