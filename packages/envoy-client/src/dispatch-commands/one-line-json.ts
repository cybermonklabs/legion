import { printableJson } from "../runner-log";

export function oneLineJson(text: string): string {
  return printableJson(JSON.stringify(text));
}

export function attributeValueText(kind: string, value: string | number): string {
  if (typeof value === "number") return String(value);
  if (kind === "string[]") {
    const list = stringList(value);
    return list === undefined ? oneLineJson(value) : printableJson(JSON.stringify(list));
  }
  const quoted = oneLineJson(value);
  return quoted === `"${value}"` ? value : quoted;
}

function stringList(text: string): string[] | undefined {
  try {
    const parsed: unknown = JSON.parse(text);
    return Array.isArray(parsed) && parsed.every((item) => typeof item === "string")
      ? parsed
      : undefined;
  } catch {
    return undefined;
  }
}
