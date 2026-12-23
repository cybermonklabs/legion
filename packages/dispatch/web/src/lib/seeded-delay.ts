export function seededDelay(seed: number, index: number, oneIn: number): boolean {
  let hash =
    (Math.imul(seed, 0x9e3779b1) ^ Math.imul(Math.floor(index / oneIn) + 1, 0x85ebca6b)) >>> 0;
  hash = Math.imul(hash ^ (hash >>> 16), 0x7feb352d) >>> 0;
  hash = Math.imul(hash ^ (hash >>> 15), 0x846ca68b) >>> 0;
  hash = (hash ^ (hash >>> 16)) >>> 0;
  return index % oneIn === hash % oneIn;
}
