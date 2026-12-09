/** The full browser lane's leg count, read where it is written: the one line `_SHARDS = <n>` of
 *  packages/dispatch/BUILD.bazel, which names the shard targets `e2e_full_shard_1` to `_<n>` and
 *  passes `<n>` to each as the `--shard` denominator. `e2e/__tests__/shard-split.test.ts` lists the
 *  split at that count. The reader is a module of its own, which imports nothing, so it can be run
 *  without the listings that file starts
 *  (.github/ci-notes/dispatch-browser.md#where-the-leg-count-is-written-and-how-it-was-chosen). */

/** The file the count is written in, from the repository root, which every refusal names. */
export const shardsFile = "packages/dispatch/BUILD.bazel";

/** A line that starts with the declaration, and the text after its `=`. */
const declaration = /^_SHARDS\s*=(.*)$/gmu;

/** The leg count `source`, the text of `shardsFile`, declares: its one line that starts
 *  `_SHARDS =`, whose value is a whole number above 0, as `--shard=<leg>/<legs>` numbers the legs.
 *  No such line, a second one, or any other value is refused, naming the file and `_SHARDS`,
 *  rather than read as some count. */
export function shardLegs(source: string): number {
  const declared = [...source.matchAll(declaration)];
  if (declared.length !== 1) {
    throw new Error(
      `${shardsFile} declares _SHARDS on ${declared.length} lines, not one: the full lane's leg ` +
        "count is the one line `_SHARDS = <n>` there"
    );
  }
  const value = declared[0]?.[1]?.trim();
  if (value === undefined || !/^[1-9][0-9]*$/u.test(value)) {
    throw new Error(
      `${shardsFile}'s _SHARDS is ${JSON.stringify(value)}, not a whole number above 0: ` +
        "the full lane's leg count, which `--shard=<leg>/<legs>` numbers the legs by"
    );
  }
  return Number(value);
}
