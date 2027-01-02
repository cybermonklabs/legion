const EPOCH_MS = 1_000_000_000_000;
const LOG_NUMBERS = new Set(["log_seq", "list_seq", "listSeq", "above", "log_last"]);
const NAME = /^(?:[0-9a-f]{64}|[0-9a-f]{32}|c[0-9]+|list-[0-9]+)$/;
const GAP = /^gap\/.*\/[0-9a-f]{32}$/;
interface Hole {
  readonly kind: string;
  readonly value: bigint | string;
}
/** @internal One walk writes the text and leaves a hole for each number and each name, whose rank only the end of it knows.
 * Numbers of the log and of the mailbox are ranked apart, and so are the names of gaps. Numbers under a key with `@` are
 * ranked among those with the same ending. */
export function ranked(value: unknown, now: number): string {
  const parts: (string | Hole)[] = [];
  const numbers = new Map<string, Set<bigint>>();
  const names = new Map<string, Set<string>>();
  const writeName = (value: string, kind: string): void => {
    names.set(kind, (names.get(kind) ?? new Set()).add(value));
    parts.push({ kind, value });
  };
  const write = (value: unknown, kind: string): void => {
    switch (typeof value) {
      case "bigint": {
        const others = numbers.get(kind) ?? new Set([0n]);
        numbers.set(kind, others.add(value));
        parts.push({ kind, value });
        return;
      }
      case "string":
        if (GAP.test(value)) {
          parts.push("gap ");
          writeName(value.slice(value.lastIndexOf("/") + 1), "gap");
        } else if (NAME.test(value)) writeName(value, kind === "gap" ? kind : "name");
        else parts.push(value, ";");
        return;
      case "number":
        parts.push(value > EPOCH_MS ? `t${value - now};` : `${value};`);
        return;
      case "object":
        break;
      default:
        parts.push(`${value};`);
        return;
    }
    if (value === null) parts.push("null;");
    else if (Array.isArray(value) || value instanceof Map || value instanceof Set) {
      parts.push("[");
      for (const item of value) write(item, kind);
      parts.push("]");
    } else {
      parts.push("{");
      for (const [key, item] of Object.entries(value)) {
        if (item === undefined) continue;
        parts.push(key, ":");
        const outer = kind === "log" ? "mailbox" : kind;
        if (key === "gap_id") write(item, "gap");
        else write(item, LOG_NUMBERS.has(key) ? "log" : (key.split("@")[1] ?? outer));
      }
      parts.push("}");
    }
  };
  write(value, "mailbox");
  const ranks = new Map<string, ReadonlyMap<bigint | string, number>>();
  for (const [kind, values] of numbers) {
    ranks.set(
      kind,
      new Map([...values].sort((a, b) => (a < b ? -1 : 1)).map((one, at) => [one, at]))
    );
  }
  for (const [kind, all] of names) {
    const sorted = [...all].sort((a, b) => a.length - b.length || (a < b ? -1 : 1));
    ranks.set(kind, new Map(sorted.map((one, at) => [one, at])));
  }
  let text = "";
  for (const part of parts) {
    text += typeof part === "string" ? part : `#${ranks.get(part.kind)?.get(part.value)};`;
  }
  return text;
}
