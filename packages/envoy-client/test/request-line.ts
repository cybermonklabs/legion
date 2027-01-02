export function requestLine(chunk: Buffer): string | undefined {
  const head = chunk.toString("latin1");
  return /^[A-Z]+ \//.test(head) ? (head.split("\r\n")[0] ?? "") : undefined;
}
