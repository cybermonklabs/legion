import { constants, createReadStream } from "node:fs";
import { open } from "node:fs/promises";
import { FrontDoorClient, FrontDoorError, FrontDoorTransportError } from "./client";

type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: string;
  titleUpdatedAt?: string;
};
type Manifest = { url: string; files: ImportFile[] };

/** The manifest on stdin, refused unless it names a URL and each file's path, local file and time. */
function readManifest(text: string): Manifest {
  let manifest: unknown;
  try {
    manifest = JSON.parse(text);
  } catch (error) {
    throw new Error("the manifest on standard input is not JSON", { cause: error });
  }
  const { url, files } = (manifest ?? {}) as { url?: unknown; files?: unknown };
  if (typeof url !== "string" || !Array.isArray(files)) {
    throw new Error("the manifest must name a url and a list of files");
  }
  for (const [index, entry] of files.entries()) {
    const { path, file, mtimeMs } = (entry ?? {}) as Partial<ImportFile>;
    if (typeof path !== "string" || typeof file !== "string" || !Number.isFinite(mtimeMs)) {
      throw new Error(`manifest file ${index} must name a path, a file and its mtimeMs`);
    }
  }
  return { url, files: files as ImportFile[] };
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

async function* bytes(manifest: Manifest, sizes: number[]): AsyncGenerator<Uint8Array> {
  const files = manifest.files.map(({ file: _file, ...entry }, index) => ({
    ...entry,
    size: sizes[index],
  }));
  yield Buffer.from(`${JSON.stringify({ files })}\n`);
  for (const file of manifest.files) {
    for await (const chunk of createReadStream(file.file)) yield chunk as Buffer;
  }
}

/** Set once the request asks for its first byte of body: from then on the store may have it. */
let sending = false;

async function run(): Promise<void> {
  const manifest = readManifest(await Bun.stdin.text());
  const sizes = await Promise.all(manifest.files.map((file) => sizeOf(file.file)));
  const client = new FrontDoorClient(manifest.url, process.env);
  const iterator = bytes(manifest, sizes);
  const body = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        sending = true;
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
  const answer = await client.post<unknown>("import", body, "application/x-ndjson");
  process.stdout.write(`${JSON.stringify(answer)}\n`);
}

try {
  await run();
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  if (!sending && !(error instanceof FrontDoorError)) {
    // Nothing of the import left this process, so the store holds none of it.
    process.stdout.write(`${JSON.stringify({ code: "NOT_SENT", message })}\n`);
    process.stderr.write(`omp-session-import: ${message}; nothing was sent\n`);
  } else {
    const outcome = error instanceof FrontDoorTransportError ? "; import outcome unknown" : "";
    process.stderr.write(`omp-session-import: ${message}${outcome}\n`);
  }
  process.exitCode = 1;
}
