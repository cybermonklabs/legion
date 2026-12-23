/** Whether the thread comparison's seeded delay control delays its pair `index`: exactly one pair
 *  in each run of `oneIn` consecutive indices, the one `seed` picks, so a launch of a multiple of
 *  `oneIn` pairs delays exactly one in `oneIn`, and the judge names each delayed pair from the
 *  seed alone. The page's hook (`e2e-delay.ts`) and the judge share this one rule. */
export function seededDelay(seed: number, index: number, oneIn: number): boolean {
  let hash =
    (Math.imul(seed, 0x9e3779b1) ^ Math.imul(Math.floor(index / oneIn) + 1, 0x85ebca6b)) >>> 0;
  hash = Math.imul(hash ^ (hash >>> 16), 0x7feb352d) >>> 0;
  hash = Math.imul(hash ^ (hash >>> 15), 0x846ca68b) >>> 0;
  hash = (hash ^ (hash >>> 16)) >>> 0;
  return index % oneIn === hash % oneIn;
}
