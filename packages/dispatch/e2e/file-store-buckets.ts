/** The file-store buckets of a run's stacks, named in this one place.
 *
 *  A run of one stack keeps the caller's bucket; a run of more gives each stack a bucket of its
 *  own, `<bucket>-worker-<index>` over the stacks' indexes 0 up to the count
 *  (`e2e/harness-pool.ts`, whose `stackBucket` names each with `stackBucketName`), beside the
 *  caller's own. `fileStoreBuckets` is that whole list, which the shard job of
 *  `.github/workflows/dispatch-browser.yaml` reads by running this file in its step "Name the
 *  stacks and the file store's buckets": the store's preparation makes each of those buckets and
 *  grows its collection before any write (`packages/envoy/internal/tests3/one-collection.sh`), so
 *  the names it grows are the names the stacks write into.
 *
 *    bun e2e/file-store-buckets.ts <bucket> <stack count>
 *
 *  prints the list, space-separated, on one line. */

/** The bucket of stack `index` in a run of more than one stack, beside the caller's `bucket`. */
export function stackBucketName(bucket: string, index: number): string {
  return `${bucket}-worker-${index}`;
}

/** Every bucket a run of `count` stacks writes into: the caller's `bucket` alone for one stack,
 *  else that bucket and each stack's own, over the indexes the stack pool starts. */
export function fileStoreBuckets(bucket: string, count: number): string[] {
  if (count === 1) return [bucket];
  return [bucket, ...Array.from({ length: count }, (_, index) => stackBucketName(bucket, index))];
}

if (import.meta.main) {
  const [bucket = "", count = ""] = Bun.argv.slice(2);
  if (bucket === "" || !/^[1-9][0-9]*$/.test(count)) {
    process.stderr.write(
      `usage: bun e2e/file-store-buckets.ts <bucket> <stack count>, a positive whole number; ` +
        `it was given: ${Bun.argv.slice(2).join(" ")}\n`
    );
    process.exit(2);
  }
  process.stdout.write(`${fileStoreBuckets(bucket, Number(count)).join(" ")}\n`);
}
