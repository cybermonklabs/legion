import { isIP } from "node:net";

export interface NoProxyEntry {
  readonly variable: "no_proxy" | "NO_PROXY";
  readonly entry: string;
}

export function noProxyEntry(
  target: URL,
  env: NodeJS.ProcessEnv = process.env
): NoProxyEntry | undefined {
  const variable = emptyish(env.no_proxy) ? "NO_PROXY" : "no_proxy";
  const list = env[variable];
  if (list === undefined || emptyish(list)) return undefined;
  const host = withoutTrailingDot(withoutBrackets(target.hostname));
  if (host === "") return undefined;
  const port = Number(target.port || (target.protocol === "https:" ? 443 : 80));
  const address = canonicalAddress(host);
  const entry = list
    .split(/[, \t\r\n]+/)
    .find((written) => written !== "" && covers(written, host, address, port));
  return entry === undefined ? undefined : { variable, entry };
}

function covers(
  written: string,
  host: string,
  address: readonly number[] | undefined,
  port: number
): boolean {
  if (written === "*") return true;
  const slash = written.indexOf("/");
  if (slash !== -1) {
    return (
      address !== undefined && inBlock(written.slice(0, slash), written.slice(slash + 1), address)
    );
  }
  const [name, entryPort] = splitPort(written);
  if (entryPort !== undefined && !(/^\d+$/.test(entryPort) && Number(entryPort) === port)) {
    return false;
  }
  const bare = withoutTrailingDot(name.replace(/^\*?\./, ""));
  if (bare === "") return false;
  if (address !== undefined) {
    const named = canonicalAddress(bare);
    return named !== undefined && sameBits(named, address, address.length * 8);
  }
  const lowered = asciiLowerCase(bare);
  return host === lowered || host.endsWith(`.${lowered}`);
}

function splitPort(written: string): [string, string | undefined] {
  if (written.startsWith("[")) {
    const close = written.indexOf("]");
    if (close === -1) return [written, undefined];
    const rest = written.slice(close + 1);
    return [written.slice(1, close), rest.startsWith(":") ? rest.slice(1) : undefined];
  }
  const parts = written.split(":");
  return parts.length === 2 ? [parts[0] ?? "", parts[1]] : [written, undefined];
}

function inBlock(written: string, prefix: string, address: readonly number[]): boolean {
  if (!/^\d+$/.test(prefix) || Number(prefix) > 255) return false;
  const inner = withoutBrackets(written);
  const bare = isIP(inner) === 6 ? inner : written;
  const network = canonicalAddress(bare);
  if (network === undefined) return false;
  const bits = isIP(bare) === 6 && network.length === 4 ? Number(prefix) - 96 : Number(prefix);
  return (
    bits >= 0 &&
    network.length === address.length &&
    bits <= network.length * 8 &&
    sameBits(network, address, bits)
  );
}

function sameBits(a: readonly number[], b: readonly number[], bits: number): boolean {
  if (a.length !== b.length) return false;
  for (let bit = 0; bit < bits; bit += 1) {
    const mask = 0x80 >> (bit % 8);
    if (((a[bit >> 3] ?? 0) & mask) !== ((b[bit >> 3] ?? 0) & mask)) return false;
  }
  return true;
}

function canonicalAddress(text: string): readonly number[] | undefined {
  const family = text.includes("%") ? 0 : isIP(text);
  if (family === 4) return text.split(".").map(Number);
  if (family !== 6) return undefined;
  const bytes = ipv6Bytes(text);
  const mapped = bytes.slice(0, 12).every((byte, at) => byte === (at < 10 ? 0 : 0xff));
  return mapped ? bytes.slice(12) : bytes;
}

function ipv6Bytes(text: string): number[] {
  const [head = "", tail = ""] = text.split("::");
  const groups = (part: string): number[] =>
    part === ""
      ? []
      : part.split(":").flatMap((group) => {
          if (!group.includes(".")) return [Number.parseInt(group, 16)];
          const [a = 0, b = 0, c = 0, d = 0] = group.split(".").map(Number);
          return [(a << 8) | b, (c << 8) | d];
        });
  const before = groups(head);
  const after = groups(tail);
  const words = [...before, ...Array(8 - before.length - after.length).fill(0), ...after];
  return words.flatMap((word) => [word >> 8, word & 0xff]);
}

function emptyish(value: string | undefined): boolean {
  return value === undefined || value === "" || value === '""' || value === "''";
}

function withoutBrackets(host: string): string {
  return host.replace(/^\[(.*)\]$/, "$1");
}

function withoutTrailingDot(host: string): string {
  return host.endsWith(".") ? host.slice(0, -1) : host;
}

function asciiLowerCase(text: string): string {
  return text.replace(/[A-Z]/g, (letter) => letter.toLowerCase());
}
