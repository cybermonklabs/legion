export type Writer = "alive" | "gone";

export function completeLines(text: string): string[] {
  const end = text.lastIndexOf("\n");
  return (end === -1 ? "" : text.slice(0, end)).split("\n").filter(Boolean);
}

export function endsWhole(text: string): boolean {
  return text === "" || text.endsWith("\n");
}

export function writtenLines(text: string, writer: Writer): string[] {
  return writer === "alive" ? completeLines(text) : text.split("\n").filter(Boolean);
}
