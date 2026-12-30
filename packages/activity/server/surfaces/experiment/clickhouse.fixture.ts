/**
 * The HTTP URL of the ClickHouse server that `file`'s store tests run against, from
 * ACTIVITY_TEST_CLICKHOUSE_URL. Bazel's ClickHouse service gives it to the package's
 * `bun_test_clickhouse` lane. Under Bazel or on GitHub Actions a missing URL fails the file, so CI
 * cannot pass these tests by skipping them; elsewhere the tests skip, and a warning names the
 * variable.
 */
export function clickhouseUrl(file: string): string | undefined {
  const url = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
  if (url) return url;
  if (process.env.TEST_SRCDIR || process.env.GITHUB_ACTIONS === "true")
    throw new Error(
      `${file}: ACTIVITY_TEST_CLICKHOUSE_URL is not set. Under Bazel and on GitHub Actions these tests must run against ClickHouse, not skip: run them as //packages/activity:bun_test_clickhouse, whose ClickHouse service gives the URL.`
    );
  console.warn(
    `${file}: the ClickHouse tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them.`
  );
  return undefined;
}
