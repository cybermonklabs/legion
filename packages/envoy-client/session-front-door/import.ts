import { createReadStream } from "node:fs";
import { stat } from "node:fs/promises";
import { FrontDoorClient, FrontDoorTransportError } from "./client";

type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: string;
  titleUpdatedAt?: string;
};
type Manifest = { url: string; files: ImportFile[] };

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

async function run(): Promise<void> {
  const manifest = JSON.parse(await Bun.stdin.text()) as Manifest;
  const sizes = await Promise.all(manifest.files.map(async (file) => (await stat(file.file)).size));
  const iterator = bytes(manifest, sizes);
  const body = new ReadableStream<Uint8Array>({
    async pull(controller) {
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
  });
  const client = new FrontDoorClient(manifest.url, process.env);
  const answer = await client.post<unknown>("import", body, "application/x-ndjson");
  process.stdout.write(`${JSON.stringify(answer)}\n`);
}

try {
  await run();
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  const outcome = error instanceof FrontDoorTransportError ? "; import outcome unknown" : "";
  process.stderr.write(`omp-session-import: ${message}${outcome}\n`);
  process.exitCode = 1;
}
