import { writeFile } from "node:fs/promises";
import { isStagingOrigin, originFrom } from "./client";
import createStorage from "./provider";

export default async function createFaultStorage(...args: Parameters<typeof createStorage>) {
  if (!isStagingOrigin(originFrom(args[0].env))) {
    throw new Error("The full-buffer fault requires the staging session store.");
  }
  const storage = await createStorage(...args);
  storage.blobTier.readToFile = async (hash: string, destination: string) => {
    let bytes: number | undefined;
    await storage.blobTier.read([hash], async (_hash, data) => {
      await writeFile(destination, data, { mode: 0o600 });
      bytes = data.length;
    });
    if (bytes === undefined) throw new Error("The session store did not return the image.");
    return bytes;
  };
  return storage;
}
