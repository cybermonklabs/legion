export function loopbackHost(): string {
  if (process.platform !== "linux") return "127.0.0.1";
  const octet = (from: number, count: number): number => from + Math.floor(Math.random() * count);
  return `127.${octet(1, 254)}.${octet(0, 256)}.${octet(1, 254)}`;
}
