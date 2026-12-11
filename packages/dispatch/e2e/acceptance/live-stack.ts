export function input(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`Set ${name} from envoy-session-delivery.sh --serve`);
  return value;
}

export const origin = new URL(input("SEND_ROW_ORIGIN"));
if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1") {
  throw new Error("SEND_ROW_ORIGIN must name the loopback Dispatch stack");
}

export const contextOptions = {
  extraHTTPHeaders: { "X-Dispatch-User": "live-delivery" },
  viewport: { height: 950, width: 1280 },
};
