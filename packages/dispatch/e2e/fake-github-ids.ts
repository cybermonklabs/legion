import { createHash } from "node:crypto";

export function hashedId(name: string): number {
  const digest = createHash("sha256").update(name).digest();
  return 100_000_000 + (digest.readUInt32BE(0) % 900_000_000);
}

export function pullRequestIdOf(repositoryId: number, number: number): number {
  return hashedId(`${repositoryId}#${number}`);
}
