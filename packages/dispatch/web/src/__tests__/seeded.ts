/** Picks that are the same on each run of one seed. */
export function seeded(seed: number): { readonly pick: <T>(from: readonly T[]) => T } {
  let state = (seed * 2_654_435_761) >>> 0;
  return {
    pick: (from) => {
      state = (state * 1_664_525 + 1_013_904_223) >>> 0;
      return from[Math.floor((state / 2 ** 32) * from.length)] as (typeof from)[number];
    },
  };
}
