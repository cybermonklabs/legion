// The object-store interface both backends implement, and the operations built on it: JSON reads at a generation and
// compare-and-swap updates.
//
// A backend has:
//   stat(bucket, name, { generation, signal }) -> { generation, size, crc32c } | null   (the live object without
//                                                                                       generation)
//   read(bucket, name, { generation, signal }) -> { data: Buffer, generation } | null   (the same)
//   download(bucket, name, generation, dest) -> { size, sha256 }                  (exactly that generation)
//   upload(bucket, name, { data } | { file }, { ifGenerationMatch }) -> { generation, size, crc32c }
//   remove(bucket, name, { generation })
//   list(bucket, prefix, { versions }) -> [{ name, generation, size, crc32c, timeCreated }]   (by name, then generation;
//                                          the live version of each name, or every version; timeCreated in ms)
// Generations are numbers; ifGenerationMatch 0 means "only when no live object exists". A failed precondition throws
// PreconditionFailed. An abort of a stat's or read's signal (an AbortSignal) ends it, and its request with it.

import { PreconditionFailed } from "./errors.mjs";
import { createFileBackend } from "./file-backend.mjs";
import { createGcsBackend } from "./gcs.mjs";

export { PreconditionFailed };

// The backend that spec names: "gcs" (the default) or "file:///<dir>".
export function openBackend(spec, env = process.env) {
  if (!spec || spec === "gcs") return createGcsBackend({ env });
  if (spec.startsWith("file://")) return createFileBackend(spec.slice("file://".length));
  throw Object.assign(new Error("unknown backend: use gcs or a file:// URL of a directory"), {
    code: "unknown-backend",
  });
}

// The live JSON object at name with the generation it was read at, or null when there is none. An abort of signal
// ends the read.
export async function readJson(backend, bucket, name, { signal } = {}) {
  const got = await backend.read(bucket, name, { signal });
  if (!got) return null;
  return { value: JSON.parse(got.data.toString("utf8")), generation: got.generation };
}

// Writes mutate(current value or null) over the generation it read, and retries a write that another writer beat, up to
// retries times. mutate may return undefined to write nothing. Returns { value, generation, attempts, written }.
export async function updateJson(backend, bucket, name, mutate, { retries = 5 } = {}) {
  for (let attempt = 1; ; attempt++) {
    const current = await readJson(backend, bucket, name);
    const next = await mutate(current ? current.value : null, current ? current.generation : 0);
    if (next === undefined)
      return {
        value: current?.value ?? null,
        generation: current?.generation ?? 0,
        attempts: attempt,
        written: false,
      };
    try {
      const put = await backend.upload(
        bucket,
        name,
        { data: Buffer.from(`${JSON.stringify(next)}\n`) },
        { ifGenerationMatch: current ? current.generation : 0 }
      );
      return { value: next, generation: put.generation, attempts: attempt, written: true };
    } catch (error) {
      if (!(error instanceof PreconditionFailed) || attempt > retries) throw error;
    }
  }
}
