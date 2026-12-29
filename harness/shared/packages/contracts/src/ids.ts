import { v4, v7 } from "uuid";

const V7_SHAPE = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$/;

export function uuidV7(): string {
  return v7({ msecs: Date.now() });
}

export function uuidV4(): string {
  return v4({});
}

export function uuidV7Time(id: string): number | undefined {
  if (!V7_SHAPE.test(id)) return undefined;
  return Number.parseInt(`${id.slice(0, 8)}${id.slice(9, 13)}`, 16);
}
