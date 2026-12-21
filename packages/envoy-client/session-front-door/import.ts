import { constants, createReadStream } from "node:fs";
import { open, readFile, stat } from "node:fs/promises";
import { join } from "node:path";
import { FRONT_DOOR_BLOB_LIMIT_BYTES, isBlobHash, isBlobTooLarge, tooLargeNotice } from "./blobs";
import { FrontDoorClient, FrontDoorError, FrontDoorTransportError, fileTooLarge } from "./client";

type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: string;
  titleUpdatedAt?: string;
};
type Manifest = { url: string; files: ImportFile[]; blobsDir?: string };

/** The manifest on stdin, refused unless it names a URL and each file's path, local file and time. */
function readManifest(text: string): Manifest {
  let manifest: unknown;
  try {
    manifest = JSON.parse(text);
  } catch (error) {
    throw new Error("the manifest on standard input is not JSON", { cause: error });
  }
  const { url, files, blobsDir } = (manifest ?? {}) as {
    url?: unknown;
    files?: unknown;
    blobsDir?: unknown;
  };
  if (typeof url !== "string" || !Array.isArray(files)) {
    throw new Error("the manifest must name a url and a list of files");
  }
  if (blobsDir !== undefined && typeof blobsDir !== "string") {
    throw new Error("the manifest's blobsDir must be a directory's path");
  }
  for (const [index, entry] of files.entries()) {
    const { path, file, mtimeMs } = (entry ?? {}) as Partial<ImportFile>;
    // The store keeps whole milliseconds; a fraction would be refused after the whole upload.
    if (typeof path !== "string" || typeof file !== "string" || !Number.isSafeInteger(mtimeMs)) {
      throw new Error(
        `manifest file ${index} must name a path, a file and its mtimeMs in whole milliseconds`
      );
    }
  }
  return { url, files: files as ImportFile[], blobsDir };
}

/** `file`'s size, read from an open of it, so a file this process cannot read fails here. */
async function sizeOf(file: string): Promise<number> {
  // Without O_NONBLOCK the open of a FIFO would wait for its writer; a regular file ignores the flag.
  const handle = await open(file, constants.O_RDONLY | constants.O_NONBLOCK);
  try {
    return (await handle.stat()).size;
  } finally {
    await handle.close();
  }
}

async function* bytes(
  manifest: Manifest,
  sizes: number[],
  allowUnproven: string[] | undefined
): AsyncGenerator<Uint8Array> {
  const files = manifest.files.map(({ file: _file, ...entry }, index) => ({
    ...entry,
    size: sizes[index],
  }));
  yield Buffer.from(`${JSON.stringify({ files, allowUnproven })}\n`);
  for (const file of manifest.files) {
    for await (const chunk of createReadStream(file.file)) yield chunk as Buffer;
  }
}

/** What of this import may have reached the store, for the line a failure prints. Never reset. */
const progress = {
  /** Set from the first byte an import request asks for, or the first image upload. */
  reached: false,
  /** Import requests the store refused whole, asking proof of images; each stored no session file. */
  refusedImports: 0,
  /** Images the store answered it holds. */
  storedImages: [] as string[],
  /** Images whose upload ended with no answer: the store may hold them. */
  unknownImages: [] as string[],
  /** Whether the current round's import request has asked for its first byte. */
  importStarted: false,
};

/** One import of the manifest's files, read from disk, with the blobs `allowUnproven` names unproven. */
async function send(
  client: FrontDoorClient,
  manifest: Manifest,
  allowUnproven: string[] | undefined
): Promise<unknown> {
  progress.importStarted = false;
  const sizes = await Promise.all(manifest.files.map((file) => sizeOf(file.file)));
  const iterator = bytes(manifest, sizes, allowUnproven);
  const body = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        progress.reached = true;
        progress.importStarted = true;
        try {
          const next = await iterator.next();
          if (next.done) controller.close();
          else controller.enqueue(next.value);
        } catch (error) {
          controller.error(error);
        }
      },
      async cancel() {
        await iterator.return(undefined);
      },
    },
    // A queue of none: the first pull is the request's own read, not the stream filling ahead of it.
    { highWaterMark: 0 }
  );
  return client.post<unknown>("import", body, "application/x-ndjson");
}

/**
 * The bytes of `hash` in omp's blob store at `blobsDir`: a regular file there that hashes to it,
 * else none. One larger than the front door takes is not read, and is named on stderr as the
 * store's refusal of it would be.
 */
async function heldBlob(blobsDir: string | undefined, hash: string): Promise<Buffer | undefined> {
  if (blobsDir === undefined) return undefined;
  const path = join(blobsDir, hash);
  try {
    const found = await stat(path);
    // A FIFO or a device there would hold the read open or run it out of memory; omp writes files.
    if (!found.isFile()) return undefined;
    if (found.size > FRONT_DOOR_BLOB_LIMIT_BYTES) {
      process.stderr.write(`omp-session-import: ${tooLargeNotice(hash, found.size)}\n`);
      return undefined;
    }
    const data = await readFile(path);
    return new Bun.SHA256().update(data).digest("hex") === hash ? data : undefined;
  } catch {
    // Missing or unreadable, as omp's localBlob treats it: this box does not hold it.
    return undefined;
  }
}

/**
 * Prove to the store that this box holds the blobs `hashes` names: send each whose bytes `blobsDir`
 * (omp's blob store on this box) holds. Answers the hashes it could not prove, naming on stderr each
 * the store refused for its size.
 */
async function prove(
  client: FrontDoorClient,
  blobsDir: string | undefined,
  hashes: readonly string[]
): Promise<string[]> {
  const unproven: string[] = [];
  for (const hash of hashes) {
    const data = await heldBlob(blobsDir, hash);
    if (!data) {
      unproven.push(hash);
      continue;
    }
    progress.reached = true;
    try {
      await client.json("blob-store", { blobs: [{ hash, data: data.toString("base64") }] });
      progress.storedImages.push(hash);
    } catch (error) {
      if (answerLost(error)) progress.unknownImages.push(hash);
      if (!isBlobTooLarge(error)) throw error;
      process.stderr.write(`omp-session-import: ${tooLargeNotice(hash, data.byteLength)}\n`);
      unproven.push(hash);
    }
  }
  return unproven;
}

/**
 * Whether a request may have reached the store with its answer lost: no answer at all, or a 502 or
 * 504 from the load balancer in front of the front door, which may have passed the whole request
 * on to a store that committed it. A call that failed for want of a token was never sent, but is
 * counted here too: unknown says only that the store may hold it.
 */
function answerLost(error: unknown): boolean {
  if (error instanceof FrontDoorTransportError) return true;
  return error instanceof FrontDoorError && (error.status === 502 || error.status === 504);
}

/** The hashes a BLOB_PROOF_REQUIRED refusal names, or none when `error` is any other or names anything but hashes. */
function proofAsked(error: unknown): string[] | undefined {
  if (!(error instanceof FrontDoorError) || error.status !== 409) return undefined;
  if (error.code !== "BLOB_PROOF_REQUIRED") return undefined;
  const { hashes } = error.detail;
  return Array.isArray(hashes) && hashes.every(isBlobHash) ? hashes : undefined;
}

async function run(): Promise<void> {
  const manifest = readManifest(await Bun.stdin.text());
  const client = new FrontDoorClient(manifest.url, process.env);
  const tried = new Set<string>();
  let allowUnproven: string[] | undefined;
  for (;;) {
    try {
      const answer = await send(client, manifest, allowUnproven);
      process.stdout.write(`${JSON.stringify(answer)}\n`);
      return;
    } catch (error) {
      // Sent again only while the store asks proof of images not yet tried, so it ends.
      const fresh = proofAsked(error)?.filter((hash) => !tried.has(hash));
      if (!fresh?.length) throw error;
      progress.refusedImports++;
      // The refused request is over; the next round's starts when it asks for its first byte.
      progress.importStarted = false;
      for (const hash of fresh) tried.add(hash);
      allowUnproven = [
        ...(allowUnproven ?? []),
        ...(await prove(client, manifest.blobsDir, fresh)),
      ];
    }
  }
}

/**
 * A failure once an earlier round reached the store: what the store is known to hold, so a caller
 * can tell it from NOT_SENT (nothing reached the store) and from a single import's unknown outcome.
 */
function partial(error: unknown, message: string) {
  const lastImport = !progress.importStarted
    ? "not sent"
    : error instanceof FrontDoorError && !answerLost(error)
      ? "refused"
      : "unknown";
  return {
    code: "PARTIAL",
    message,
    refusedImports: progress.refusedImports,
    storedImages: progress.storedImages,
    unknownImages: progress.unknownImages,
    lastImport,
    ...(lastImport === "refused" && error instanceof FrontDoorError
      ? { refusalCode: error.code }
      : {}),
  };
}

try {
  await run();
} catch (error) {
  const message =
    fileTooLarge(error)?.message ?? (error instanceof Error ? error.message : String(error));
  if (!progress.reached && !(error instanceof FrontDoorError)) {
    // Nothing of the import left this process, so the store holds none of it.
    process.stdout.write(`${JSON.stringify({ code: "NOT_SENT", message })}\n`);
    process.stderr.write(`omp-session-import: ${message}; nothing was sent\n`);
  } else if (progress.refusedImports > 0) {
    process.stdout.write(`${JSON.stringify(partial(error, message))}\n`);
    process.stderr.write(`omp-session-import: ${message}; an earlier round reached the store\n`);
  } else {
    const outcome = answerLost(error) ? "; import outcome unknown" : "";
    process.stderr.write(`omp-session-import: ${message}${outcome}\n`);
  }
  process.exitCode = 1;
}
