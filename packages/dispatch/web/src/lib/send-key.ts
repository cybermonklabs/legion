import { uuidV7, uuidV7Time } from "@legion/contracts/ids";

export function newSendKey(): string {
  return uuidV7();
}

export function keyMintedAt(key: string): number | undefined {
  return uuidV7Time(key);
}
